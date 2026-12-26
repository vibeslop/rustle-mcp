"""Trains the letter model on what fetch.py stored.

    python train.py NAME STEPS

Weights go to $EARS/NAME: ema.pt is the model, last.pt what a stopped run carries on from.
INIT names weights to begin from. PEAK is the highest learning rate, WARM the steps until it,
CUR the steps with short, clean clips only, EARS_SEC the seconds of sound in a batch, HOLD the
languages that are tested and never trained on.
"""

import collections
import json
import math
import os
import random
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor

import numpy as np
import torch
import torch.nn.functional as F
from mixing import NOISE, echo, gather, microphone, over, sounds
from model import Ears
from splits import recordings

ROOT = os.environ.get("EARS", "/content/ears")

name, steps = sys.argv[1], int(sys.argv[2])
dev = os.environ.get("EARS_DEV", "cuda")
SEC = int(os.environ.get("EARS_SEC", "384"))
GPU = dev == "cuda"
DT = torch.float16 if GPU and torch.cuda.get_device_properties(0).major < 8 else torch.bfloat16
R = random.Random(1)
E = os.environ.get
PEAK = float(E("PEAK", "6e-4"))
WARM = int(E("WARM", "2000"))
CUR = int(E("CUR", "4000"))
EVERY = int(E("EVERY", "2000"))
STOP = int(E("STOP", "0")) or steps
ONLY = set(E("ONLY", "").split())
HOLD = set(E("HOLD", "").split())
NOW = [0]
GROW = E("GROW", "").split()
G0, GE = int(E("G0", "1500")), int(E("GE", "600"))
O = f"{ROOT}/{name}"
os.makedirs(O, exist_ok=True)


def files(split):
    return recordings(ROOT, split, ONLY, HOLD)


V = ["<blank>", " ", "'"] + list("abcdefghijklmnopqrstuvwxyz\u0300\u0301\u0302\u0303\u0304\u0306\u0309\u030c\u031b\u0323")
json.dump(V, open(O + "/vocab.json", "w"), ensure_ascii=False)
I = {a: i for i, a in enumerate(V)}


class Set:
    def __init__(s, f):
        s.l = os.path.basename(f).rsplit("-", 2)[0]
        s.k = os.path.basename(f)[:-5]
        s.x = np.memmap(f[:-5] + ".u8", dtype="uint8", mode="r").reshape(-1, 80)
        s.t = json.load(open(f))

    def get(s, i):
        o, n, y = s.t[i][:3]
        y = [I[a] for a in y if a in I]
        rep = sum(a == b for a, b in zip(y, y[1:]))
        return (np.array(s.x[o : o + n]), y) if y and len(y) + rep < (n + 3) // 4 else None


S = {}
LOCK = threading.Lock()
remaining = collections.defaultdict(list)


def scan():
    gather(ROOT + "/data")
    with LOCK:
        for f in files("train"):
            if f not in S:
                S[f] = Set(f)
        if not S:
            raise ValueError(f"No training recordings selected in {ROOT}/data")


def sample():
    with LOCK:
        return pick()


def known(ls):  # two languages first, then two more at a time
    if not GROW:
        return ls
    k = 2 + 2 * max(0, (NOW[0] - G0) // GE + 1) if NOW[0] >= G0 else 2
    return [l for l in GROW[:k] if l in ls] or ls


LANGUAGE_WEIGHTS = {"en": 16, **{a: 2.2 for a in "es pt fr de it ru uk pl tr ar he fa hi bn ta te id vi th ko ja zh nl".split()}}


def pick():
    ls = sorted({s.l for s in S.values()})
    ls = known(ls)
    l = R.choices(ls, [LANGUAGE_WEIGHTS.get(a, 1) * sum(len(q.x) for q in S.values() if q.l == a) ** 0.4 for a in ls])[0]
    c = [s for s in S.values() if s.l == l]
    s = R.choices(c, [len(a.t) ** 0.7 for a in c])[0]
    if not remaining[s.k]:
        remaining[s.k] = list(range(len(s.t)))
        R.shuffle(remaining[s.k])
    return s, remaining[s.k].pop()


def aug(x, r):
    x = torch.from_numpy(x).float() / 8 - 23
    sp = r.choice((0.9, 1, 1.1, 1))
    if sp != 1:
        x = F.interpolate(x.T[None], scale_factor=1 / sp, mode="linear")[0].T
    return x


def after(x):  # half the time something goes on after the last word: the last moment held, or the room
    if R.random() < 0.5:
        return x
    k = R.randrange(20, 221)
    return torch.cat(
        [x, x[-1:].repeat(k, 1) if R.random() < 0.5 else x[x.mean(1).argsort()[: max(4, len(x) // 15)]][torch.randint(max(4, len(x) // 15), (k,))]]
    )


def batch():
    want = []
    easy = NOW[0] < CUR
    hard = min(1, max(0, NOW[0] - CUR) / CUR)
    most = 600 if NOW[0] < CUR / 2 else 900 + 700 * hard  # short clean clips first, then everything
    while len(want) < 480:
        s, i = sample()
        g = s.get(i)
        if not g or len(g[0]) > most:
            continue
        if not easy and len(g[0]) < 700 and R.random() < 0.18:  # two people, or two languages, one after the other
            s2, i2 = sample()
            h = s2.get(i2)
            if h and len(h[0]) < 700:
                gap = np.full((R.randrange(0, 90), 80), int(max(0, min(g[0].min(), h[0].min()) + R.randrange(20))), "uint8")
                g = (np.concatenate([g[0], gap, h[0]]), g[1] + [I[" "]] + h[1])
        want.append(g)
    want.sort(key=lambda g: len(g[0]))
    out = []
    cur = []
    for g in want:
        if cur and (len(cur) + 1) * len(g[0]) * 1.12 > SEC * 100:
            out.append(cur)
            cur = []
        cur.append(g)
    if len(cur) > 4:
        out.append(cur)
    res = []
    for b in out:
        X = [aug(g[0], R) for g in b]
        X = [echo(a) if R.random() < 0.2 else a for a in X]
        X = [after(microphone(a) if R.random() < 0.4 else a) for a in X]
        Y = [g[1] for g in b]
        ok = [i for i in range(len(b)) if len(Y[i]) * 1.12 < (len(X[i]) + 3) // 4]
        X = [X[i] for i in ok]
        Y = [Y[i] for i in ok]
        T = max(map(len, X))
        T = (T + 63) // 64 * 64
        x = torch.full((len(X), T, 80), -15.9)
        n = torch.tensor([len(a) for a in X])
        for i, a in enumerate(X):
            x[i, : len(a)] = a
        for i, a in enumerate(X):
            if easy:
                break
            u = R.random() / max(0.05, hard)
            m = len(a)
            if u < 0.12:  # other voices under it
                q = X[R.randrange(len(X))]
                x[i, :m] = over(a, q.repeat((m + len(q) - 1) // len(q), 1)[:m], R.uniform(5, 20))
            elif u < 0.6 and NOISE:
                x[i, :m] = over(a, sounds(m), R.uniform(0, 20))
            elif u < 0.68:  # steady noise
                x[i, :m] = over(a, torch.randn(m, 80) * 0.6 + torch.linspace(0, R.uniform(-4, 4), 80), R.uniform(2, 25))
            for _ in range(2):
                w = R.randrange(0, 2 + int(12 * hard))
                f = R.randrange(0, 80 - w)
                x[i, :, f : f + w] = a.mean()
            for _ in range(max(1, m // 120)):
                w = R.randrange(0, 2 + int(21 * hard))
                t = R.randrange(0, max(1, m - w))
                x[i, t : t + w] = a.mean()
        res.append((norm(x, n), n, Y))
    R.shuffle(res)
    return res


def norm(x, n):  # one gain per clip, so quiet and loud speech look alike
    m = torch.stack([a[:k].mean() for a, k in zip(x, n)])
    return ((x - m[:, None, None]) / 4).clamp(-4, 4)


def dist(a, b):
    p = list(range(len(b) + 1))
    for i, c in enumerate(a, 1):
        q = [i]
        for j, d in enumerate(b, 1):
            q.append(min(p[j] + 1, q[-1] + 1, p[j - 1] + (c != d)))
        p = q
    return p[-1]


def greedy(m, xs):
    o = []
    for i in range(0, len(xs), 32):
        b = xs[i : i + 32]
        T = (max(map(len, b)) + 31) // 32 * 32
        x = torch.full((len(b), T, 80), -15.9)
        n = torch.tensor([len(a) for a in b])
        for k, a in enumerate(b):
            x[k, : len(a)] = torch.from_numpy(np.array(a)).float() / 8 - 23
        with torch.no_grad():
            l, _, k = m(norm(x, n).to(dev), n.to(dev))
        for r, t in zip(l.argmax(-1).cpu().tolist(), k.tolist()):
            r = r[:t]
            o.append("".join(V[c] for q, c in zip([0] + r, r) if c and c != q))
    return o


def evaluate(m):
    m.eval()
    res = {}
    sh = {}
    for f in files("test"):
        s = Set(f)
        G = [(s.x[t[0] : t[0] + t[1]], t[2]) for t in s.t[:16]]
        H = greedy(m, [g[0] for g in G])
        res[s.l] = 100 * sum(dist(g[1], h) for g, h in zip(G, H)) / sum(len(g[1]) for g in G)
        sh[s.l] = (G[0][1], H[0])
    m.train()
    return res, sh


def mean_error(scores, languages):
    values = [scores[language] for language in languages if language in scores]
    return sum(values) / len(values) if values else float("nan")


if __name__ == "__main__":
    torch.manual_seed(1)
    scan()
    m = Ears(len(V), drop=0.02).to(dev)
    np_ = sum(p.numel() for p in m.parameters())
    print(f"{np_ / 1e6:.2f}M params, {len(V)} letters", flush=True)
    if E("INIT") and not os.path.exists(O + "/last.pt"):
        m.load_state_dict({k: v.float() for k, v in torch.load(E("INIT"), map_location="cpu").items()})
        print("began from", E("INIT"), flush=True)
    dec = [p for p in m.parameters() if p.dim() > 1]
    oth = [p for p in m.parameters() if p.dim() < 2]
    opt = torch.optim.AdamW([{"params": dec, "weight_decay": 0.02}, {"params": oth, "weight_decay": 0}], 1e-3, betas=(0.9, 0.98))
    it = 0
    C = O + "/last.pt"
    if os.path.exists(C):
        z = torch.load(C, map_location=dev)
        m.load_state_dict(z["m"])
        opt.load_state_dict(z["o"])
        it = z["it"]
        print("resumed at", it, flush=True)
    NOW[0] = it
    ema = [p.detach().clone() for p in m.parameters()] if not os.path.exists(C) else [e.to(dev) for e in z["ema"]]
    sc = torch.amp.GradScaler("cuda", enabled=GPU and DT == torch.float16)
    ex = ThreadPoolExecutor(4)
    fut = collections.deque(ex.submit(batch) for _ in range(4))
    t0 = time.time()
    al = 0
    k = 0
    sec = 0
    while it < min(STOP, steps):
        bs = fut.popleft().result()
        fut.append(ex.submit(batch))
        for x, n, Y in bs:
            lr = PEAK * min((it + 1) / WARM, 0.5 * (1 + math.cos(math.pi * min(1, it / steps))) + 0.01)
            for g in opt.param_groups:
                g["lr"] = lr
            with torch.autocast(dev, dtype=DT):
                l, md, nn_ = m(x.to(dev, non_blocking=True), n.to(dev, non_blocking=True))
            y = torch.tensor([c for a in Y for c in a], device=dev)
            yl = torch.tensor([len(a) for a in Y], device=dev)
            nl = ((n + 3) // 4).to(dev)
            loss = (
                sum(
                    w * F.ctc_loss(q.float().log_softmax(-1).transpose(0, 1), y, nl, yl, reduction="sum", zero_infinity=True)
                    for w, q in ((0.7, l), (0.3, md))
                )
                / yl.sum()
            )
            opt.zero_grad()
            sc.scale(loss).backward()
            sc.unscale_(opt)
            gn = torch.nn.utils.clip_grad_norm_(m.parameters(), 2.0)
            if sc.is_enabled():
                sc.step(opt)
            elif math.isfinite(gn.item()):
                opt.step()
            sc.update()
            it += 1
            NOW[0] = it
            k += 1
            al += loss.item()
            sec += n.sum().item() / 100
            with torch.no_grad():
                torch._foreach_lerp_(ema, list(m.parameters()), 1 - min(0.9995, it / (it + 100)))
            if it % 200 == 0:
                print(f"{torch.cuda.max_memory_allocated() / 1e9 if GPU else 0:.1f} GB", end=" ")
                print(
                    f"{it} [{len(known(sorted({q.l for q in S.values()})))}] loss {al / k:.3f} lr {lr:.1e} {(time.time() - t0) / k * 1000:.0f} ms/step {sec / (time.time() - t0):.0f}x",
                    flush=True,
                )
                al = 0
                k = 0
                sec = 0
                t0 = time.time()
            if it % EVERY == 0 or it == steps:
                keep = [p.detach().clone() for p in m.parameters()]
                with torch.no_grad():
                    for p, e in zip(m.parameters(), ema):
                        p.copy_(e)
                r, sh = evaluate(m)
                first = mean_error(r, "en es fr de ru ar hi ja zh ko vi tr id sw th pl".split())
                trained = mean_error(r, {s.l for s in S.values()})
                held = mean_error(r, sorted(HOLD))
                print(
                    f"== {it} letter error: first 16 {first:.1f}% trained {trained:.1f}% held out {held:.1f}% |",
                    " ".join(f"{a}:{b:.0f}" for a, b in r.items()),
                    flush=True,
                )
                for a in ("en", "ka", "he"):
                    print("   ", a, sh.get(a), flush=True)
                torch.save({k_: v.cpu() for k_, v in m.state_dict().items()}, O + "/ema.pt")
                with torch.no_grad():
                    for p, e in zip(m.parameters(), keep):
                        p.copy_(e)
                torch.save({"m": m.state_dict(), "o": opt.state_dict(), "ema": ema, "it": it}, C + ".new")
                os.replace(C + ".new", C)
                scan()
                t0 = time.time()
            if it >= min(STOP, steps):
                break
