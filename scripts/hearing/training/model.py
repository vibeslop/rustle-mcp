"""The letter model: a Conformer that writes the sounds of speech, a letter or none every 0.04 s (CTC)."""

import torch
import torch.nn as nn
import torch.nn.functional as F


class Block(nn.Module):
    def __init__(s, D, H, ff, k, drop):
        super().__init__()
        s.H = H
        s.f1 = nn.ModuleList([nn.LayerNorm(D), nn.Linear(D, ff), nn.Linear(ff, D)])
        s.f2 = nn.ModuleList([nn.LayerNorm(D), nn.Linear(D, ff), nn.Linear(ff, D)])
        s.na = nn.LayerNorm(D)
        s.q = nn.Linear(D, 3 * D)
        s.o = nn.Linear(D, D)
        s.nc = nn.LayerNorm(D)
        s.p1 = nn.Linear(D, 2 * D)
        s.dw = nn.Conv1d(D, D, k, padding=k // 2, groups=D)
        s.nd = nn.LayerNorm(D)
        s.p2 = nn.Linear(D, D)
        s.nf = nn.LayerNorm(D)
        s.d = drop

    def ff(s, m, x):
        return F.dropout(m[2](F.silu(m[1](m[0](x)))), s.d, s.training)

    def forward(s, x, mask, rot, pad):
        x = x + 0.5 * s.ff(s.f1, x)
        B, T, D = x.shape
        q, k, v = s.q(s.na(x)).view(B, T, 3, s.H, D // s.H).permute(2, 0, 3, 1, 4)
        c, n = rot

        def r(a):
            a0, a1 = a.chunk(2, -1)
            return torch.cat([a0 * c - a1 * n, a1 * c + a0 * n], -1).to(v.dtype)

        a = F.scaled_dot_product_attention(r(q), r(k), v, attn_mask=mask)
        x = x + F.dropout(s.o(a.transpose(1, 2).reshape(B, T, D)), s.d, s.training)
        h = F.glu(s.p1(s.nc(x)), -1).masked_fill(pad[..., None], 0)
        h = s.nd(s.dw(h.transpose(1, 2)).transpose(1, 2))
        x = x + F.dropout(s.p2(F.silu(h)), s.d, s.training)
        return s.nf(x + 0.5 * s.ff(s.f2, x))


class Ears(nn.Module):
    def __init__(s, V, D=256, L=12, H=4, ff=768, k=31, drop=0.05):
        super().__init__()
        s.D, s.H = D, H
        s.c1 = nn.Conv2d(1, 64, 3, 2, 1)
        s.c2 = nn.Conv2d(64, 64, 3, 2, 1, groups=64)
        s.c3 = nn.Conv2d(64, 64, 1)
        s.inp = nn.Linear(64 * 20, D)
        s.b = nn.ModuleList([Block(D, H, ff, k, drop) for _ in range(L)])
        s.out = nn.Linear(D, V)
        s.back = nn.Linear(V, D)
        s.mid = L // 2

    def forward(s, x, n):  # x: B,T,80 in log energy, scaled near unit
        h = F.silu(s.c1(x[:, None]))
        h = F.silu(s.c3(s.c2(h)))
        h = s.inp(h.transpose(1, 2).flatten(2))
        T = h.shape[1]
        n = (n + 3) // 4
        pad = torch.arange(T, device=h.device)[None] >= n[:, None]
        mask = ~pad[:, None, None, :]
        w = s.D // s.H // 2
        f = 10000 ** (-torch.arange(w, device=h.device) / w)
        a = torch.arange(T, device=h.device)[:, None] * f
        rot = (a.cos(), a.sin())
        mid = None
        for i, b in enumerate(s.b):
            h = b(h, mask, rot, pad)
            if i == s.mid:
                mid = s.out(h)
                h = h + s.back(mid.float().softmax(-1).to(h.dtype))
        return s.out(h), mid, n
