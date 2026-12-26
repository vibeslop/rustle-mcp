"""Packs the voice network (internal/hearing/voices.go) into 4-bit weights, and writes a reference for its test.

    python pack_voices.py VOICES.pt EARS.pt OUT.bin REFERENCE.json

VOICES.pt comes from training and EARS.pt is the letter model it was trained on.
Matrices are packed as pack_ears.py packs them, and everything else is half precision.
"""

import json
import sys
from pathlib import Path

import numpy as np
import torch
import torchaudio
from pack_ears import half, matrix
from training.model import Ears
from training.voices import Voice

LAYERS = 2


def main():
    voices, ears, target, reference = sys.argv[1:5]
    z = {k: v.float() for k, v in torch.load(voices, map_location="cpu").items()}
    blocks = 1 + max(int(k.split(".")[1]) for k in z if k.startswith("d."))
    names = ["a", "mel"] + [f"{n}.{i}" for i in range(blocks) for n in ("d", "n", "u", "v")] + ["m", "c", "e"]
    out = []
    for n in names:
        w = z[n + ".weight"]
        if w.dim() == 2:
            packed, z[n + ".weight"] = matrix(w)
            out.append(packed)
        else:
            out.append(half(w))
        out.append(half(z[n + ".bias"]))
    Path(target).write_bytes(b"".join(out))
    print(f"{target}: {sum(map(len, out))} bytes")

    e = torch.load(ears, map_location="cpu")
    m = Ears(e["out.weight"].shape[0]).eval()
    m.load_state_dict({k: v.float() for k, v in e.items()})
    v = Voice().eval()
    v.load_state_dict(z)
    t = np.arange(24000) / 16000
    pcm = (0.3 * np.sin(2 * np.pi * (180 + 90 * t) * t) * (1 + np.sin(2 * np.pi * 4 * t)) + 0.05 * np.sin(2 * np.pi * 2500 * t * t)).astype("float32")
    f = torchaudio.compliance.kaldi.fbank(
        torch.from_numpy(pcm)[None], num_mel_bins=80, sample_frequency=16000, dither=0.0, snip_edges=False, high_freq=-400
    )
    x = ((f - f.mean()) / 4).clamp(-4, 4)[None]
    with torch.no_grad():
        h = v.early(m, x, LAYERS)
        voice = v.pool(v.frames(h), torch.ones(1, 1, h[0].shape[1], dtype=torch.bool))[0, 0]
    Path(reference).write_text(json.dumps({"steps": h[0].shape[1], "voice": [round(float(q), 5) for q in voice]}))


if __name__ == "__main__":
    main()
