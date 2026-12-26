"""Fetches music and everyday sounds to put under speech, as spectrograms.

    python fetch_mix.py fma     thousands of tracks of the Free Music Archive, two excerpts of each
    python fetch_mix.py fsd     FSD50K's clips

Only what its licence lets anybody use for anything is kept. Everything lands in $EARS/data.
A few hundred recordings are not enough: a model learns them by heart and is lost with others.
"""

import io
import json
import os
import random
import sys
import tempfile
import urllib.request
from concurrent.futures import ProcessPoolExecutor

import av
import numpy as np
import pyarrow.parquet as pq
import torch
import torchaudio

ROOT = os.environ.get("EARS", "/content/ears")
H = "https://huggingface.co/datasets/"
PIECE = 25  # seconds


def excerpts(job):
    """Spectrograms of up to `count` pieces of a recording."""
    data, count, seed = job
    torch.set_num_threads(1)
    r, out = random.Random(seed), []
    try:
        with av.open(io.BytesIO(data)) as c:
            s = c.streams.audio[0]
            long = float(s.duration * s.time_base) if s.duration else 0
            for k in range(count):
                if long > 2 * PIECE:
                    c.seek(int(r.uniform(k, k + 1) / count * (long - PIECE) / s.time_base), stream=s)
                elif k:
                    break
                to, x, n = av.AudioResampler(format="flt", layout="mono", rate=16000), [], 0
                for f in c.decode(s):
                    x += [q.to_ndarray().reshape(-1) for q in to.resample(f)]
                    n += len(x[-1]) if x else 0
                    if n > PIECE * 16000:
                        break
                x = np.concatenate(x)[: PIECE * 16000]
                if len(x) < 8000 or np.abs(x).max() < 1e-3:
                    continue
                f = torchaudio.compliance.kaldi.fbank(
                    torch.from_numpy(x.copy())[None],
                    num_mel_bins=80,
                    sample_frequency=16000,
                    dither=0.0,
                    snip_edges=False,
                    high_freq=-400,
                    energy_floor=1e-10,
                )
                out.append(np.clip((f.numpy() + 23) * 8, 0, 255).round().astype("uint8"))
    except Exception:
        pass
    return out


def tables(urls):
    for u in urls:
        with tempfile.NamedTemporaryFile(dir=ROOT) as f:
            urllib.request.urlretrieve(u, f.name)
            for g in pq.ParquetFile(f.name).iter_batches(batch_size=64):
                yield from g.to_pylist()


def tree(d):
    return [x["path"] for x in json.load(urllib.request.urlopen(f"https://huggingface.co/api/datasets/{d}/tree/main/data?limit=1000", timeout=60))]


def fma():
    d = "benjamin-paine/free-music-archive-commercial-16khz-full"
    for r in tables([f"{H}{d}/resolve/main/{p}" for p in tree(d)]):
        if r["license"] not in (5, 7):  # sampling and FMA's own terms
            yield r["audio"]["bytes"], 2


def fsd():
    free = {}
    for part in ("dev", "eval"):
        u = f"{H}Fhrozen/FSD50k/resolve/main/metadata/{part}_clips_info_FSD50K.json"
        free.update({k: v["license"] for k, v in json.load(urllib.request.urlopen(u, timeout=120)).items()})
    d = "philgzl/fsd50k"
    for r in tables([f"{H}{d}/resolve/main/{p}" for p in tree(d) if "/dev-" in p]):
        terms = free.get(os.path.basename(r["name"]).split("_")[0], "")
        if "/by/" in terms or "zero" in terms:
            yield r["audio"], 1


def main():
    kind = sys.argv[1]
    os.makedirs(f"{ROOT}/data", exist_ok=True)
    out, index, n = f"{ROOT}/data/{kind}-mix-noise", [], 0
    with ProcessPoolExecutor(os.cpu_count()) as pool, open(out + ".u8.part", "wb") as f:
        jobs = []

        def store(job):
            nonlocal n
            for x in job.result():
                f.write(x.tobytes())
                index.append((n, len(x), "music" if kind == "fma" else "noise"))
                n += len(x)

        for i, (data, count) in enumerate({"fma": fma, "fsd": fsd}[kind]()):
            jobs.append(pool.submit(excerpts, (data, count, i)))
            while len(jobs) > 64:
                store(jobs.pop(0))
            if i % 1000 == 0:
                print(kind, i, f"{n / 360000:.1f} h", flush=True)
        for j in jobs:
            store(j)
    os.replace(out + ".u8.part", out + ".u8")
    with open(out + ".json.part", "w") as index_file:
        json.dump(index, index_file)
    os.replace(out + ".json.part", out + ".json")
    print(f"DONE {kind}: {len(index)} pieces, {n / 360000:.1f} h", flush=True)


if __name__ == "__main__":
    main()
