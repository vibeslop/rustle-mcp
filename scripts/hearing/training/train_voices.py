"""Trains the network that tells voices apart, on what fetch_voices.py stored.

    python train_voices.py

It hears twelve seconds of people taking turns, over music and noise, through the first LAY
layers of the letter model ($VOICES/ears.pt, its ema.pt), and learns to distinguish speakers.
$VOICES/voices.pt is the result. It must be trained again whenever the letter model is.
"""

import collections
import glob
import json
import math
import os
import random
import time
from concurrent.futures import ThreadPoolExecutor

import numpy as np
import torch
import torch.nn as nn
import torch.nn.functional as F
from mixing import NOISE, echo, gather, over, sounds
from model import Ears
from splits import recordings
from voices import Voice

R = random.Random(1)
ROOT = os.environ.get("VOICES", "/content/voices")

STEPS = int(os.environ.get("VSTEPS", "24000"))
LAY = int(os.environ.get("LAY", "2"))
TAG = os.environ.get("TAG", "voices")
dev = "cuda"
z = torch.load(ROOT + "/ears.pt", map_location="cpu")
L = 1 + max(int(k.split(".")[1]) for k in z if k.startswith("b."))
ears = Ears(z["out.weight"].shape[0], L=L)
ears.load_state_dict(z)
ears.b = ears.b[:LAY]
ears = ears.to(dev).eval().requires_grad_(False)


def early(x):
    return Voice.early(ears, x, LAY)


S = collections.defaultdict(list)
lang = {}
gather(ROOT + "/data")
for f in recordings(ROOT, "train"):
    x = np.memmap(f[:-5] + ".u8", dtype="uint8", mode="r").reshape(-1, 80)
    t = json.load(open(f))
    k = os.path.basename(f)
    for r in t:
        S[r[2]].append((x, r[0], r[1]))
        lang[r[2]] = k.split("-")[0]
S = {k: v for k, v in S.items() if len(v) > 1}
names = sorted(S)
R.shuffle(names)
held = [k for k in names if not k.startswith("ami")][:500]
hs = set(held)
names = [k for k in names if k not in hs]
I = {k: i for i, k in enumerate(names)}
print(TAG, "layers", LAY, len(names), "voices,", sum(len(v) for v in S.values()), "clips,", sum(map(len, NOISE.values())), "noises", flush=True)
json.dump(len(names), open(ROOT + "/voices.json", "w"))
BL = collections.defaultdict(list)
for k in names:
    BL[lang[k]].append(k)
curve = torch.stack([torch.cos(math.pi * k * (torch.arange(80) + 0.5) / 80) for k in range(1, 7)])


def room(x, s=1.0):
    return (
        x + (torch.randn(6) * torch.tensor([1.2, 0.9, 0.6, 0.5, 0.4, 0.3]) * s) @ curve + R.uniform(-1.5, 1.5) * s
    )  # another microphone, further or nearer


def cutof(k, n):
    x, o, m = R.choice(S[k])
    a = R.randrange(max(1, m - n + 1))
    return torch.from_numpy(np.array(x[o + a : o + min(m, a + n)])).float() / 8 - 23


def seq():  # twelve seconds of people taking turns
    ls = list(BL)
    same = R.random() < 0.7
    l = R.choices(ls, [len(BL[a]) ** 0.5 for a in ls])[0]
    parts = []
    who = []
    at = 0
    one = R.random() < 0.6
    tilt = R.random()
    mic = (torch.randn(6) * torch.tensor([1.2, 0.9, 0.6, 0.5, 0.4, 0.3])) @ curve
    while at < 1140:
        n = min(1200 - at, int(100 * R.choice((0.8, 1.2, 1.6, 2, 2.6, 3.4))))
        k = R.choice(BL[l] if same else names)
        c = cutof(k, n)
        if len(c) < 60:
            continue
        c = (c + mic if one else room(c)) if tilt < 0.8 else c
        parts.append(c)
        who.append((at, at + len(c), I[k]))
        at += len(c)
    x = torch.cat(parts)[:1200]
    if len(x) < 1200:
        x = torch.cat([x, x[: 1200 - len(x)]])
    if R.random() < 0.2:
        x = echo(x)
    u = R.random()
    if u < 0.5 and NOISE:
        x = over(x, sounds(1200), R.uniform(0, 22))
    elif u < 0.6:
        x = over(x, torch.randn(1200, 80) * 0.6, R.uniform(5, 25))
    return ((x - x.mean()) / 4).clamp(-4, 4), who


def batch():
    q = [seq() for _ in range(40)]
    x = torch.stack([a for a, _ in q])
    M = max(len(w) for _, w in q)
    on = torch.zeros(len(q), M, 300, dtype=torch.bool)
    y = torch.full((len(q), M), -1)
    for i, (_, w) in enumerate(q):
        for j, (a, b, k) in enumerate(w):
            a, b = a // 4, min(300, b // 4)
            if b - a >= 12:
                on[i, j, a:b] = True
                y[i, j] = k
    on[..., 0] |= ~on.any(-1)
    return x, on, y


def eer(p, n):
    v = torch.cat([p, n])
    y = torch.cat([torch.ones_like(p), torch.zeros_like(n)])
    o = v.argsort(descending=True)
    y = y[o]
    fr = 1 - y.cumsum(0) / y.sum()
    fa = (1 - y).cumsum(0) / (1 - y).sum()
    i = (fr - fa).abs().argmin()
    return 100 * (fr[i] + fa[i]).item() / 2, v[o][i].item()


@torch.no_grad()
def embed(v, xs):  # each alone, like a phrase between pauses
    o = []
    for i in range(0, len(xs), 64):
        b = xs[i : i + 64]
        T = (max(map(len, b)) + 3) // 4 * 4
        x = torch.stack([F.pad((a - a.mean()) / 4, (0, 0, 0, T - len(a))) for a in b]).clamp(-4, 4).to(dev)
        on = torch.zeros(len(b), 1, T // 4, dtype=torch.bool, device=dev)
        for k, a in enumerate(b):
            on[k, 0, : max(1, len(a) // 4)] = True
        with torch.autocast(dev, dtype=torch.float16):
            f = v.frames(early(x))
        o.append(v.pool(f, on)[:, 0])
    return torch.cat(o)


# Optional: conversations with who speaks at which second, prepared by hand.
POD = np.load(ROOT + "/pod.npy", mmap_mode="r") if os.path.exists(ROOT + "/pod.npy") else []
PL = json.load(open(ROOT + "/pod.json")) if len(POD) else []


def podcast(v):  # real conversations: snippets of 1.6 s, same person or not
    o = []
    for e in range(len(PL)):
        x = torch.from_numpy(np.array(POD[e])).float() / 8 - 23
        n = len(x) // 1200
        x = x[: n * 1200].reshape(n, 1200, 80)
        x = ((x - x.mean((1, 2), keepdim=True)) / 4).clamp(-4, 4)
        f = []
        with torch.no_grad():
            for i in range(0, n, 16):
                with torch.autocast(dev, dtype=torch.float16):
                    f.append(v.frames(early(x[i : i + 16].to(dev))).float())
            f = torch.cat(f).flatten(0, 1)
            X = []
            K = []
            for t, l in PL[e][::4]:
                k = int(t * 25)
                g = f[max(0, k - 20) : k + 20]
                if len(g) > 20:
                    X.append(v.pool(g[None], torch.ones(1, 1, len(g), dtype=torch.bool, device=dev))[0, 0])
                    K.append(l)
        m = torch.stack(X)
        m = m @ m.T
        same = torch.tensor([[a == b for b in K] for a in K], device=dev)
        up = torch.ones_like(same).triu(3)
        o.append(eer(m[same & up], m[~same & up]))
    return "podcasts " + " ".join(f"{a:.0f}%@{b:.2f}" for a, b in o) + f" mean {sum(a for a, _ in o) / len(o):.1f}"


def score(v):
    v.eval()
    r = random.Random(3)
    st = R.getstate()
    R.seed(3)
    X = []
    K = []
    for k in held:
        for c in r.sample(S[k], min(3, len(S[k]))):
            x, o, m = c
            n = min(m, 200)
            a = r.randrange(m - n + 1)
            X.append(room(torch.from_numpy(np.array(x[o + a : o + a + n])).float() / 8 - 23))
            K.append(k)
    e = embed(v, X)
    s = e @ e.T
    same = torch.tensor([[a == b for b in K] for a in K], device=dev)
    near = torch.tensor([[lang[a] == lang[b] for b in K] for a in K], device=dev)
    up = torch.ones_like(same).triu(1)
    a, th = eer(s[same & up], s[~same & near & up])
    res = [f"held out {a:.1f}% at {th:.2f}"]
    for f in sorted(glob.glob(ROOT + "/data/*-ami-test.json")):
        x = np.memmap(f[:-5] + ".u8", dtype="uint8", mode="r").reshape(-1, 80)
        m = collections.defaultdict(list)
        for q in json.load(open(f)):
            if q[1] >= 100:
                m[q[3]].append(q)
        P = []
        N = []
        for q in m.values():
            q = r.sample(q, min(160, len(q)))
            e = embed(v, [torch.from_numpy(np.array(x[a[0] : a[0] + min(a[1], 300)])).float() / 8 - 23 for a in q])
            s = e @ e.T
            same = torch.tensor([[a[2] == b[2] for b in q] for a in q], device=dev)
            up = torch.ones_like(same).triu(1)
            P.append(s[same & up])
            N.append(s[~same & up])
        if P:
            a, th = eer(torch.cat(P), torch.cat(N))
            res.append(f"{os.path.basename(f)[:3]} meetings {a:.1f}% at {th:.2f}")
    if PL:
        res.append(podcast(v))
    R.setstate(st)
    v.train()
    return ", ".join(res)


v = Voice().to(dev)
C = nn.Parameter(F.normalize(torch.randn(len(names), 96), dim=-1).to(dev))
opt = torch.optim.AdamW([{"params": v.parameters(), "weight_decay": 0.01}, {"params": [C], "weight_decay": 1e-4}], 3e-3)
print(sum(p.numel() for p in v.parameters()), "weights", flush=True)
sc = torch.amp.GradScaler("cuda")
ex = ThreadPoolExecutor(max(2, (os.cpu_count() or 2)))
fut = collections.deque(ex.submit(batch) for _ in range(8))
t0 = time.time()
al = 0
for it in range(1, STEPS + 1):
    x, on, y = fut.popleft().result()
    fut.append(ex.submit(batch))
    lr = 4e-3 * min(it / 500, 0.5 * (1 + math.cos(math.pi * it / STEPS)) + 0.01)
    mg = 0.2 * min(1, it / (STEPS * 0.4))
    for g in opt.param_groups:
        g["lr"] = lr
    with torch.autocast(dev, dtype=torch.float16):
        with torch.no_grad():
            h = early(x.to(dev, non_blocking=True))
        f = v.frames(h)
    e = v.pool(f, on.to(dev))
    y = y.to(dev)
    ok = y >= 0
    c = (e[ok] @ F.normalize(C, dim=-1).T).clamp(-0.999, 0.999)
    t = y[ok]
    g = c.gather(1, t[:, None])
    g = torch.where(g > -math.cos(mg), torch.cos(torch.acos(g) + mg), g)
    loss = F.cross_entropy(30 * c.scatter(1, t[:, None], g.to(c.dtype)), t)
    opt.zero_grad()
    sc.scale(loss).backward()
    sc.unscale_(opt)
    nn.utils.clip_grad_norm_(v.parameters(), 1.0)
    sc.step(opt)
    sc.update()
    al += loss.item()
    if it % 200 == 0:
        print(f"{TAG} {it} loss {al / 200:.2f} {(time.time() - t0) / 200 * 1000:.0f} ms/step", flush=True)
        al = 0
        t0 = time.time()
    if it % 2000 == 0 or it == STEPS:
        print(f"== {TAG} {it} wrong: {score(v)}", flush=True)
        torch.save({k: p.half().cpu() for k, p in v.state_dict().items()}, f"{ROOT}/{TAG}.pt")
        t0 = time.time()
print("DONE", TAG, flush=True)
