"""What happens to speech on its way to a recording: music under it, a room, a poor microphone.

Everything works on spectrograms, as natural logarithms of energy in 80 bands, 100 rows a second.
"""

import glob
import json
import math
import os
import random

import numpy as np
import torch
import torch.nn.functional as F

R = random.Random(2)
HERTZ = 700 * (torch.linspace(1127 * math.log(1 + 20 / 700), 1127 * math.log(1 + 7600 / 700), 82) / 1127).exp() - 700
# How many separate frequencies a band adds up, which is how much two sounds in it can cancel out.
APART = ((HERTZ[2:] - HERTZ[:-2]) / 47).clamp(min=1)
CURVE = torch.stack([torch.cos(math.pi * k * (torch.arange(80) + 0.5) / 80) for k in range(1, 7)])


def loud(x, share):
    """How loud the loudest `share` of x is: speech is measured where somebody talks, not in its pauses."""
    p = x.exp().mean(1)
    return p.topk(max(1, int(len(p) * share)))[0].mean().log().item()


def over(a, q, decibels):
    """Speech a with q that much quieter under it. Waves meet in any phase, so bands gain and lose."""
    q = q + loud(a, 0.4) - loud(q, 1) - decibels * math.log(10) / 10
    c = torch.randn(len(a) + 1, 80)
    c = ((c[1:] + c[:-1]) / 2 / APART.sqrt()).clamp(-0.97, 0.97)
    a, q = a.exp(), q.exp()
    return (a + q + 2 * c * (a * q).sqrt()).clamp(min=1e-10).log()


def echo(x):
    """The room answering: every moment lingers in those after it."""
    k = torch.arange(1, 70)
    h = (-13.8 * k * 0.01 / R.uniform(0.2, 1.0)).exp()
    h = torch.cat([torch.ones(1), h / h.sum() * 10 ** (-R.uniform(-2, 12) / 10)]).flip(0)
    p = F.pad(x.exp().T[:, None], (len(h) - 1, 0))
    return F.conv1d(p, h[None, None])[:, 0].T.clamp(min=1e-10).log()


def microphone(x):
    if R.random() < 0.2:  # a telephone, or an old recording
        low, high = R.uniform(100, 400), R.uniform(3000, 5000)
        x = x - torch.where((HERTZ[1:-1] < low) | (HERTZ[1:-1] > high), R.uniform(3, 9), 0.0)
    return x + (torch.randn(6) * torch.tensor([1.2, 0.9, 0.6, 0.5, 0.4, 0.3])) @ CURVE


NOISE = {}


def gather(folder):
    """Takes in what fetch_mix.py and fetch.py's mix stored there."""
    for f in glob.glob(folder + "/*-mix-noise.json"):
        if f not in NOISE:
            x = np.memmap(f[:-5] + ".u8", dtype="uint8", mode="r").reshape(-1, 80)
            NOISE[f] = [(x, a, n) for a, n, _ in json.load(open(f))]


def sounds(m):
    """m rows of music or noise."""
    files = list(NOISE)
    f = R.choices(files, [{"fma": 5, "fsd": 3}.get(os.path.basename(f)[:3], 2) for f in files])[0]
    q, o, k = R.choice(NOISE[f])
    st = o + R.randrange(max(1, k - m))
    q = torch.from_numpy(np.array(q[st : min(o + k, st + m)])).float() / 8 - 23
    return q.repeat((m + len(q) - 1) // len(q), 1)[:m]
