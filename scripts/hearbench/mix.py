"""Mixes real, openly licensed sounds into scenes whose contents are known exactly.

    python mix.py <work> [seed]     # writes <work>/scenes/*.wav and <work>/truth.json

Each scene is 20 s. "apart" holds three sounds one after another, "pair" two at once,
"crowd" four at once, and "film" speech over music over an effect. Levels differ by up to
15 dB. The clips (README.md says which, and their licences) stay in the work folder.
"""
import io
import json
import pathlib
import sys

import librosa
import numpy as np
import soundfile as sf

RATE, SECONDS = 16000, 20
GAP = 1.0  # pauses shorter than this belong to one sound: a dog barking, a person talking


def load(path):
    x, _ = librosa.load(path, sr=RATE, mono=True)
    return x


def active(x, floor=-30):
    """[start, end) sample ranges where a clip is within 30 dB of its loudest 10 ms."""
    n = RATE // 100
    level = np.sqrt(np.mean(x[: len(x) // n * n].reshape(-1, n) ** 2, axis=1) + 1e-12)
    on = 20 * np.log10(level / level.max()) > floor
    spans, start = [], None
    for i, v in enumerate(np.append(on, False)):
        if v and start is None:
            start = i
        elif not v and start is not None:
            if spans and start - spans[-1][1] < GAP * 100:
                spans[-1][1] = i
            elif i - start >= 3:  # shorter is a stray click
                spans.append([start, i])
            start = None
    return [(a * n, b * n) for a, b in spans]


def main(work):
    work = pathlib.Path(work)
    rng = np.random.default_rng(int(sys.argv[2]) if len(sys.argv) > 2 else 7)
    effects = {}
    for row in (work / "files.txt").read_text().split():
        effects.setdefault(row.split(":")[0], []).append(work / "clips/esc" / row.split(":")[1])
    music = sorted((work / "clips/music").iterdir())
    if (work / "clips/speech").exists():
        speech = [load(p) for p in sorted((work / "clips/speech").iterdir())]
    else:
        import pyarrow.parquet as pq
        speech = [sf.read(io.BytesIO(r["bytes"]))[0].astype(np.float32) for r in pq.read_table(work / "clips/clean/validation-00000-of-00001.parquet")["audio"].to_pylist()]
    songs = [load(m) for m in music]
    names = sorted(effects)
    # Every kind of effect turns up about equally often.
    deck = []

    def effect(limit=5.0):
        nonlocal deck
        if not deck:
            deck = list(rng.permutation(names))
        name = str(deck.pop())
        x = load(rng.choice(effects[name]))
        spans = active(x)
        x = x[spans[0][0] : min(spans[-1][1], spans[0][0] + int(limit * RATE))]
        return name, x

    def mix(kind, k):
        scene, sounds, stems = np.zeros(RATE * SECONDS, np.float32), [], []

        def add(name, x, at, db):
            spans = active(x)
            loud = np.concatenate([x[a:b] for a, b in spans])
            x = x * 10 ** ((db - 23) / 20) / np.sqrt(np.mean(loud**2))
            at = int(at * RATE)
            x = x[: len(scene) - at]
            scene[at : at + len(x)] += x
            stem = np.zeros_like(scene)
            stem[at : at + len(x)] = x
            stems.append((name, stem))
            for a, b in spans:
                if a < len(x):
                    sounds.append({"name": name, "start": (at + a) / RATE, "end": (at + min(b, len(x))) / RATE, "db": round(float(db), 1)})

        if kind == "apart":
            for i in range(3):
                n, x = effect(4.5)
                add(n, x, 0.7 + i * 6.3 + rng.uniform(0, 0.8), rng.uniform(-10, 0))
        elif kind == "pair":
            for i in range(2):  # two pairs, each overlapping
                n, x = effect()
                at = 0.6 + i * 9.5 + rng.uniform(0, 1)
                add(n, x, at, 0)
                m, y = effect()
                add(m, y, at + rng.uniform(0.3, max(0.4, len(x) / RATE * 0.6)), rng.uniform(-15, 0))
        elif kind == "crowd":
            at = rng.uniform(1, 5)
            for i in range(4):
                n, x = effect()
                add(n, x, at + rng.uniform(0, 3.5), 0 if i == 0 else rng.uniform(-15, 0))
        else:
            song = songs[k % len(songs)]
            off = rng.integers(RATE * 20, len(song) - RATE * 21)
            a, b = rng.uniform(0, 3), rng.uniform(16, 20)
            add("music", song[off : off + int((b - a) * RATE)], a, rng.uniform(-15, -5))
            add("speech", speech[rng.integers(len(speech))][: RATE * 12], rng.uniform(2, 6), 0)
            n, x = effect()
            add(n, x, rng.uniform(4, 12), rng.uniform(-10, 0))
        return scene, sounds, stems

    truth = {}
    for folder in ("scenes", "stems"):
        (work / folder).mkdir(exist_ok=True)
    for kind in ("apart", "pair", "crowd", "film"):
        for k in range(10):
            scene, sounds, stems = mix(kind, k)
            name = f"{kind}-{k}"
            peak = np.abs(scene).max()
            sf.write(work / "scenes" / f"{name}.wav", scene / max(1, peak / 0.95), RATE, subtype="PCM_16")
            for i, (n, stem) in enumerate(stems):  # what perfect separation would give
                sf.write(work / "stems" / f"{name}.{i}.{n}.wav", stem / max(1, peak / 0.95), RATE, subtype="PCM_16")
            truth[name] = sounds
    (work / "truth.json").write_text(json.dumps(truth, indent=1))
    print(len(truth), "scenes,", sum(map(len, truth.values())), "sounds")


main(sys.argv[1])
