"""The network that tells voices apart: 96 numbers for any stretch of speech, close together when one person said both."""

import torch
import torch.nn as nn
import torch.nn.functional as F


class Voice(nn.Module):
    """It hears the letter model's first layers, which know what a voice does, and the spectrum itself."""

    def __init__(self, inner=256, wide=160, pool=128, size=96, blocks=3):
        super().__init__()
        self.a, self.mel = nn.Linear(inner, wide), nn.Linear(320, wide)
        self.d = nn.ModuleList([nn.Conv1d(wide, wide, 9, padding=4 * (k + 1), dilation=k + 1, groups=wide) for k in range(blocks)])
        self.n = nn.ModuleList([nn.LayerNorm(wide) for _ in range(blocks)])
        self.u = nn.ModuleList([nn.Linear(wide, 2 * wide) for _ in range(blocks)])
        self.v = nn.ModuleList([nn.Linear(2 * wide, wide) for _ in range(blocks)])
        self.m, self.c, self.e = nn.LayerNorm(wide), nn.Linear(wide, pool + 1), nn.Linear(2 * pool, size)
        self.drop = nn.Dropout(0.1)

    @staticmethod
    def early(ears, x, layers):
        """What `layers` layers of the letter model make of levelled spectrograms, and those by the step."""
        h = F.silu(ears.c1(x[:, None]))
        h = F.silu(ears.c3(ears.c2(h)))
        h = ears.inp(h.transpose(1, 2).flatten(2))
        steps, w = h.shape[1], ears.D // ears.H // 2
        turn = torch.arange(steps, device=x.device)[:, None] * 10000 ** (-torch.arange(w, device=x.device) / w)
        for b in ears.b[:layers]:
            h = b(h, None, (turn.cos(), turn.sin()), torch.zeros(h.shape[:2], dtype=torch.bool, device=x.device))
        return h, F.pad(x, (0, 0, 0, max(0, 4 * steps - x.shape[1])))[:, : 4 * steps].reshape(len(x), steps, 320)

    def frames(self, heard):
        h, spectrum = heard
        x = F.silu(self.a(h) + self.mel(spectrum))
        for d, n, u, v in zip(self.d, self.n, self.u, self.v):
            x = x + v(self.drop(F.silu(u(n(d(x.transpose(1, 2)).transpose(1, 2))))))
        return self.c(self.m(x))

    def pool(self, frames, on):
        """The voice of each stretch: `on` is batch, stretch, step."""
        v, w = frames[..., :-1].float(), frames[..., -1].float()
        a = w[:, None].masked_fill(~on, -1e4).softmax(-1)
        mean = a @ v
        spread = (a @ v**2 - mean * mean).clamp(min=1e-4).sqrt()
        return F.normalize(self.e(torch.cat([mean, spread], -1)), dim=-1)
