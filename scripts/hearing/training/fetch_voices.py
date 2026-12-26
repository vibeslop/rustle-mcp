"""Fetches speech with a name for each speaker, as spectrograms.

    python fetch_voices.py KIND LANGUAGE HOURS SPLIT [SECONDS_PER_SPEAKER]

KIND is cv (Common Voice), mls or ls (LibriSpeech, read books), ami (meetings; LANGUAGE is the
microphone, ihm or sdm) or mix (MUSAN's music and noises). Everything lands in $VOICES/data.
"""

import collections
import csv
import io
import json
import os
import sys
import tempfile
import time
import urllib.error
import urllib.request

ROOT = os.environ.get("VOICES", "/content/voices")
import tarfile

import av
import numpy as np
import torch
import torchaudio

torch.set_num_threads(1)
csv.field_size_limit(1 << 30)
kind, l, hours, split = sys.argv[1], sys.argv[2], float(sys.argv[3]), sys.argv[4]
H = "https://huggingface.co/datasets/"
CV = {"zh": "zh-CN", "sv": "sv-SE"}
if kind == "ls" and split != "train":
    sys.exit("This LibriSpeech importer reads train.other.500 only.")
os.makedirs(f"{ROOT}/data", exist_ok=True)
out = f"{ROOT}/data/{l}-{kind}-{split}"
if os.path.exists(out + ".json"):
    sys.exit()
fo = open(out + ".u8.part", "wb")
T = []
n = 0
per = collections.Counter()
t0 = time.time()
CAP = float(sys.argv[5]) if len(sys.argv) > 5 else 60  # seconds of one speaker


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


def add(b, who, *more):
    global n
    if per[who] > CAP * 100:
        return
    try:
        x = pcm(b)
    except Exception:
        return
    if len(x) < 16000 * (0.8 if more else 1.6):
        return
    f = feats(x[: 16 * 16000])
    fo.write(f.tobytes())
    T.append((n, len(f), who, *more))
    n += len(f)
    per[who] += len(f)


class Pipe(io.RawIOBase):
    def __init__(s, u):
        s.u, s.at = u, 0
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
            except Exception:
                pass
        raise IOError("download stopped")


def cv():
    c = CV.get(l, l)
    who = {}
    for r in csv.DictReader(
        io.StringIO(urllib.request.urlopen(f"{H}fsicoli/common_voice_22_0/resolve/main/transcript/{c}/{split}.tsv", timeout=120).read().decode()),
        delimiter="\t",
        quoting=csv.QUOTE_NONE,
    ):
        who[r["path"]] = r["client_id"][:24]
    many = collections.Counter(who.values())
    for sh in range(40):
        try:
            t = tarfile.open(fileobj=Pipe(f"{H}fsicoli/common_voice_22_0/resolve/main/audio/{c}/{split}/{c}_{split}_{sh}.tar"), mode="r|*")
        except urllib.error.HTTPError:
            return
        for m in t:
            w = who.get(m.name.split("/")[-1])
            if w and m.isfile() and many[w] > 2:
                add(t.extractfile(m).read(), l + w)
            if n > hours * 360000:
                return


def table(urls, who, more=lambda r: ()):
    import pyarrow.parquet as pq

    for u in urls:
        with tempfile.NamedTemporaryFile(dir=ROOT) as f:
            try:
                for a in range(3):
                    try:
                        urllib.request.urlretrieve(u, f.name)
                        break
                    except urllib.error.HTTPError:
                        raise
                    except Exception:
                        time.sleep(3)
            except urllib.error.HTTPError:
                continue
            p = pq.ParquetFile(f.name)
            for g in p.iter_batches(batch_size=32):
                for r in g.to_pylist():
                    add(r["audio"]["bytes"], who(r), *more(r))
                    if n > hours * 360000:
                        return


def tree(d, p):
    return [x["path"] for x in json.load(urllib.request.urlopen(f"https://huggingface.co/api/datasets/{d}/tree/main/{p}?limit=1000", timeout=60))]


def mls():
    table(
        [
            f"{H}facebook/multilingual_librispeech/resolve/main/{p}"
            for p in tree("facebook/multilingual_librispeech", l)
            if os.path.basename(p).startswith(split + "-")
        ],
        lambda r: f"mls{l}{r['speaker_id']}",
    )


def ls():
    ps = tree("openslr/librispeech_asr", "all/train.other.500")
    table([f"{H}openslr/librispeech_asr/resolve/main/{p}" for p in ps[:: max(1, len(ps) // 10)]], lambda r: f"ls{r['speaker_id']}")


def ami():
    table(
        [f"{H}edinburghcstr/ami/resolve/main/{p}" for p in tree("edinburghcstr/ami", l) if f"/{split}-" in p][: 6 if split == "train" else 4],
        lambda r: "ami" + r["speaker_id"],
        lambda r: (r["meeting_id"], r["begin_time"], r["end_time"]),
    )


def noise():
    t = tarfile.open(fileobj=Pipe("https://www.openslr.org/resources/17/musan.tar.gz"), mode="r|gz")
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


for a in range(3):
    try:
        {"cv": cv, "mls": mls, "ls": ls, "ami": ami, "mix": noise}[kind]()
        break
    except Exception as e:
        if a == 2:
            raise
        print(l, kind, "Error retry", repr(e)[:160], flush=True)
if not T:
    sys.exit(f"No recordings found for {l} {kind} {split}")
fo.close()
os.replace(out + ".u8.part", out + ".u8")
with open(out + ".json.part", "w") as index_file:
    json.dump(T, index_file)
os.replace(out + ".json.part", out + ".json")
print(f"{l} {kind} {split}: {n / 360000:.1f} h, {len(T)} pieces, {len(per)} voices, {time.time() - t0:.0f} s", flush=True)
