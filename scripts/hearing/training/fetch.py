"""Fetches speech of one language from one source and stores it as spectrograms with what they say.

    python fetch.py KIND LANGUAGE HOURS SPLIT [FLEURS_NAME]

KIND is yt, yt1.. (YODAS, captioned YouTube videos; the number skips that many hundred files),
cv (Common Voice), fl (FLEURS, whose SPLIT may be test) or mix (MUSAN's music and noises, SPLIT
noise). Everything lands in $EARS/data. A run whose file is there already ends at once.
"""

import csv
import io
import json
import os
import sys
import tarfile
import time
import urllib.request

import av
import numpy as np
import torch
import torchaudio
from text import clean, shared

ROOT = os.environ.get("EARS", "/content/ears")

torch.set_num_threads(1)
csv.field_size_limit(1 << 30)
kind, l, hours, split = sys.argv[1], sys.argv[2], float(sys.argv[3]), (sys.argv + ["train"])[4]
H = "https://huggingface.co/datasets/"
CV = {"zh": "zh-CN", "he": "he", "hy": "hy-AM", "pa": "pa-IN", "ne": "ne-NP", "sv": "sv-SE", "ga": "ga-IE"}
YT = {"he": "iw"}
sys.setrecursionlimit(9999)
if kind.startswith("yt") and split != "train":
    sys.exit("YODAS has no separate test split in this importer.")
out = f"{ROOT}/data/{l}-{kind}-{split}"
if os.path.exists(out + ".json"):
    sys.exit()
os.makedirs(os.path.dirname(out), exist_ok=True)
fo = open(out + ".u8.part", "wb")
T = []
DONE = set()
n = 0
t0 = time.time()
drop = 0


def pcm(b):
    with av.open(io.BytesIO(b)) as c:
        r = av.AudioResampler(format="flt", layout="mono", rate=16000)
        x = [f.to_ndarray().reshape(-1) for fr in c.decode(c.streams.audio[0]) for f in r.resample(fr)] + [
            f.to_ndarray().reshape(-1) for f in r.resample(None)
        ]
    return np.concatenate(x)


def feats(x):
    f = torchaudio.compliance.kaldi.fbank(
        torch.from_numpy(x.copy())[None], num_mel_bins=80, sample_frequency=16000, dither=0.0, snip_edges=False, high_freq=-400, energy_floor=1e-10
    )
    return np.clip((f.numpy() + 23) * 8, 0, 255).round().astype("uint8")


def add(x, s):
    global n, drop
    c = clean(l, s)
    y = c and shared(l, c)
    d = len(x) / 16000
    if not y or not 1 <= d <= 16 or not 2.5 < len(y) / d < 24:
        drop += 1
        return
    f = feats(x)
    fo.write(f.tobytes())
    T.append((n, len(f), y, c))
    n += len(f)


class Pipe(io.RawIOBase):
    def __init__(s, u):
        s.u, s.at, s.r = u, 0, None
        s.open()

    def open(s):
        s.r = urllib.request.urlopen(urllib.request.Request(s.u, headers={"Range": f"bytes={s.at}-"}), timeout=60)
        if s.at == 0:
            s.all = int((s.r.headers.get("Content-Range") or "/0").split("/")[-1]) or int(s.r.headers.get("Content-Length") or 0)

    def readable(s):
        return True

    def read(s, k=-1):
        for a in range(8):
            try:
                b = s.r.read(k)
            except Exception:
                b = b""
            if b or (s.all and s.at >= s.all):
                s.at += len(b)
                return b
            time.sleep(1 + 2 * a)
            try:
                s.open()
            except urllib.error.HTTPError as e:
                if e.code == 416:
                    return b""
            except Exception:
                pass
        raise IOError("download stopped")


def stream(u):
    return tarfile.open(fileobj=Pipe(u), mode="r|*")


def yodas():
    for sh in range(100 * int(kind[2:] or 0), 400 + 100 * int(kind[2:] or 0)):
        try:
            t = stream(f"{H}espnet/yodas3.1/resolve/main/data/{YT.get(l, l)}/audio/{sh:04d}.tar")
        except urllib.error.HTTPError:
            return
        part = {}
        for m in t:
            if not m.isfile():
                continue
            k, _, e = m.name.rpartition(".")
            b = t.extractfile(m).read()
            if part.get("k") != k:
                part = {"k": k}
            part[e] = b
            if "json" in part and "webm" in part:
                if k in DONE:
                    continue  # a retry reads the same files again
                DONE.add(k)
                j = json.loads(part["json"])
                tr = j.get("transcript") or []
                tr = json.loads(tr) if isinstance(tr, str) else tr
                if len(tr) < 3 or (j.get("transcript_lang") or l)[:2] not in (l, YT.get(l)):
                    continue
                try:
                    x = pcm(part["webm"])
                except Exception:
                    continue
                w = []
                used = 0  # whole captions joined into 4 to 14 second pieces
                for a in tr:
                    if used > 600:
                        break
                    if w and (a["start"] - (w[-1]["start"] + w[-1]["duration"]) > 600 or a["start"] + a["duration"] - w[0]["start"] > 14000):
                        s0, s1 = w[0]["start"], min(w[-1]["start"] + w[-1]["duration"], a["start"])
                        add(x[max(0, s0 - 100) * 16 : (s1 + 100) * 16], " ".join(q["text"] for q in w))
                        used += (s1 - s0) / 1000
                        w = []
                    w.append(a)
                if n > hours * 360000:
                    return


def cv():
    c = CV.get(l, l)
    rows = {}
    for r in csv.DictReader(
        io.StringIO(urllib.request.urlopen(f"{H}fsicoli/common_voice_22_0/resolve/main/transcript/{c}/{split}.tsv", timeout=120).read().decode()),
        delimiter="\t",
        quoting=csv.QUOTE_NONE,
    ):
        rows[r["path"]] = r["sentence"]
    for sh in range(60):
        try:
            t = stream(f"{H}fsicoli/common_voice_22_0/resolve/main/audio/{c}/{split}/{c}_{split}_{sh}.tar")
        except urllib.error.HTTPError:
            return
        for m in t:
            s = rows.pop(m.name.split("/")[-1], None)
            if s and m.isfile():
                try:
                    x = pcm(t.extractfile(m).read())
                except Exception:
                    continue
                add(x, s)
                if n > hours * 360000:
                    return


def noise():
    # Music and noises to put under speech, as one long recording cut into pieces.
    t = tarfile.open(fileobj=Pipe("https://openslr.elda.org/resources/17/musan.tar.gz"), mode="r|gz")
    import collections

    have = collections.Counter()
    for m in t:
        k = m.name.split("/")[1] if m.name.count("/") > 1 else ""
        if not m.name.endswith(".wav") or k not in ("music", "noise") or have[k] > hours * 180000:
            continue
        try:
            x = pcm(t.extractfile(m).read())[: 120 * 16000]
        except Exception:
            continue
        if len(x) < 8000:
            continue
        f = feats(x)
        fo.write(f.tobytes())
        T.append((sum(have.values()), len(f), k))
        have[k] += len(f)
        if all(have[q] > hours * 180000 for q in ("music", "noise")):
            return


def fl():

    c = (sys.argv + ["", "", ""])[5]
    part = {"train": "train", "test": "dev"}[split]
    rows = {}
    for r in csv.reader(
        io.StringIO(urllib.request.urlopen(f"{H}google/fleurs/resolve/main/data/{c}/{part}.tsv", timeout=120).read().decode()),
        delimiter="\t",
        quoting=csv.QUOTE_NONE,
    ):
        rows[r[1]] = r[2]
    tt = stream(f"{H}google/fleurs/resolve/main/data/{c}/audio/{part}.tar.gz")
    for m in tt:
        s = rows.pop(m.name.split("/")[-1], None)
        if s and m.isfile():
            try:
                x = pcm(tt.extractfile(m).read())
            except Exception:
                continue
            if len(x) <= 16 * 16000:
                add(x, s)
            if n > hours * 360000:
                return


for a in range(6):
    try:
        {"yt": yodas, "yt1": yodas, "yt2": yodas, "yt3": yodas, "cv": cv, "fl": fl, "mix": noise}[kind]()
        break
    except Exception as e:
        if a == 5:
            raise
        print(l, kind, "Error retry", repr(e)[:120], flush=True)
        time.sleep(10 * 3 ** min(a, 3))
if not T:
    sys.exit(f"No recordings found for {l} {kind} {split}")
fo.close()
os.replace(out + ".u8.part", out + ".u8")
with open(out + ".json.part", "w") as index_file:
    json.dump(T, index_file, ensure_ascii=False)
os.replace(out + ".json.part", out + ".json")
print(
    f"{l} {kind} {split}: {n / 360000:.1f} h, {len(T)} pieces, {drop} dropped, {time.time() - t0:.0f} s | {T[0][2][:70] if T else ''} | {T[-1][2][:70] if T else ''}",
    flush=True,
)
