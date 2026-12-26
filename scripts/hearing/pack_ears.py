"""Packs the letter model (internal/hearing/letters.go) into 4-bit weights, and writes a reference for its test.

    python pack_ears.py CHECKPOINT_DIR OUT.bin [REFERENCE.json]

CHECKPOINT_DIR holds ema.pt and vocab.json from training.
A matrix is cut into panels of 16 outputs, and each panel into runs of 32 inputs: 16
half-precision scales, then two weights a byte, the order the kernel reads them in.
Everything else is half precision.
"""

import json
import sys
from pathlib import Path

import numpy as np
import torch

RUN, COLS = 32, 16


def half(v):
    return v.detach().float().numpy().astype("<f2").tobytes()


def matrix(w):
    out, inputs = w.shape
    w = torch.nn.functional.pad(w.float(), (0, -inputs % RUN, 0, -out % COLS))
    # panel, run, 16 outputs, 32 inputs
    f = w.reshape(-1, COLS, w.shape[1] // RUN, RUN).permute(0, 2, 1, 3)
    peak = f.gather(3, f.abs().argmax(3, keepdim=True))
    best, scale, q = torch.full(peak.shape, 1e30), torch.ones_like(peak), torch.zeros_like(f)
    for r in np.linspace(0.5, 1.05, 45):
        s = torch.from_numpy((peak * float(r) / -8).numpy().astype("<f2").astype("<f4"))
        s = torch.where(s == 0, torch.ones_like(s), s)
        v = (f / s).round().clamp(-8, 7)
        e = ((v * s - f) ** 2).sum(3, keepdim=True)
        b = e < best
        best, scale, q = torch.minimum(e, best), torch.where(b, s, scale), torch.where(b, v, q)
    n = (q.permute(0, 1, 3, 2).numpy() + 8).astype("uint8").reshape(*q.shape[:2], -1)  # run by run, 16 outputs of one input together
    s = scale[..., 0].numpy().astype("<f2")
    both = n[..., 0::2] | n[..., 1::2] << 4
    dequantized = (q * scale).permute(0, 2, 1, 3).reshape(w.shape)[:out, :inputs]
    return b"".join(s[p, r].tobytes() + both[p, r].tobytes() for p in range(q.shape[0]) for r in range(q.shape[1])), dequantized


def main():
    folder, target = sys.argv[1:3]
    z = {k: v.float() for k, v in torch.load(folder + "/ema.pt", map_location="cpu").items()}
    letters = json.loads((Path(folder) / "vocab.json").read_text())
    names, out = ["c1.weight", "c1.bias", "c2.weight", "c2.bias", "c3.weight", "c3.bias", "inp"], []
    depth = 1 + max(int(k.split(".")[1]) for k in z if k.startswith("b."))
    for i in range(depth):
        names += [
            f"b.{i}.{n}"
            for n in (
                "f1.0.weight",
                "f1.0.bias",
                "f1.1",
                "f1.2",
                "na.weight",
                "na.bias",
                "q",
                "o",
                "nc.weight",
                "nc.bias",
                "p1",
                "dw.weight",
                "dw.bias",
                "nd.weight",
                "nd.bias",
                "p2",
                "f2.0.weight",
                "f2.0.bias",
                "f2.1",
                "f2.2",
                "nf.weight",
                "nf.bias",
            )
        ]
    for n in names + ["out", "back"]:
        if n + ".weight" in z and z[n + ".weight"].dim() == 2:
            packed, z[n + ".weight"] = matrix(z[n + ".weight"])
            z[n + ".bias"] = torch.from_numpy(z[n + ".bias"].numpy().astype("<f2").astype("<f4"))
            out += [packed, half(z[n + ".bias"])]
        else:
            z[n] = torch.from_numpy(z[n].numpy().astype("<f2").astype("<f4"))
            out.append(half(z[n]))
    Path(target).write_bytes(b"".join(out))
    print(f"{target}: {sum(map(len, out)) / 1e6:.2f} MB, {len(letters)} letters: {json.dumps(''.join(letters[1:]), ensure_ascii=False)}")
    if len(sys.argv) > 3:
        import torchaudio
        from training.model import Ears

        m = Ears(len(letters)).eval()
        m.load_state_dict(z)
        t = np.arange(24000) / 16000
        pcm = (0.3 * np.sin(2 * np.pi * (180 + 90 * t) * t) * (1 + np.sin(2 * np.pi * 4 * t)) + 0.05 * np.sin(2 * np.pi * 2500 * t * t)).astype(
            "float32"
        )
        f = torchaudio.compliance.kaldi.fbank(
            torch.from_numpy(pcm)[None], num_mel_bins=80, sample_frequency=16000, dither=0.0, snip_edges=False, high_freq=-400
        )
        x = ((f - f.mean()) / 4).clamp(-4, 4)[None]
        with torch.no_grad():
            y = m(x, torch.tensor([x.shape[1]]))[0][0]
        def values(v):
            return [round(float(q), 4) for q in v.flatten()]

        reference = {"mel": values(f[:: len(f) // 5]), "every": len(f) // 5, "scores": values(y[::6]), "steps": len(y)}
        Path(sys.argv[3]).write_text(json.dumps(reference))


if __name__ == "__main__":
    main()
