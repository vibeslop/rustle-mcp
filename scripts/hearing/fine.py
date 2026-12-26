"""Writes internal/hearing/weights/fmn10.bin, the frame-level sound model Rustle embeds, from
the checkpoint its authors publish, and checks that the checkpoint is the pinned one.

    curl -LO https://github.com/theMoro/EfficientSED/releases/download/v0.0.1/fmn10%2Btf-256_strong.pt
    python scripts/hearing/fine.py fmn10+tf-256_strong.pt     # needs torch and numpy

Batch normalisation is folded into the convolution before it. Matrices become 8-bit integers
with a scale per output; depthwise kernels, 2% of the weights, and vectors stay float32.
internal/hearing/fine.go reads the tensors back in the same order.
"""

import hashlib
import pathlib
import sys

import numpy as np
import torch

SOURCE = "20510a4235433d3d0867a812fbb1f985c4221e54eb338f5a5842f50d9cff2683"
TARGET = pathlib.Path(__file__).parents[2] / "internal/hearing/weights/fmn10.bin"

data = pathlib.Path(sys.argv[1]).read_bytes()
if hashlib.sha256(data).hexdigest() != SOURCE:
    sys.exit("not the pinned checkpoint")
state = {k.removeprefix("net."): v.numpy() for k, v in torch.load(sys.argv[1], map_location="cpu", weights_only=True).items()}
exact = "--float" in sys.argv  # for measuring what 8 bits cost
target = pathlib.Path(sys.argv[sys.argv.index("--float") + 1]) if exact else TARGET
out = bytearray()


def vector(v):
    out.extend(np.asarray(v, "<f4").tobytes())


def matrix(w):
    """Rows are outputs."""
    if exact:
        return vector(w)
    scale = np.abs(w).max(1) / 127
    vector(scale)
    out.extend(np.round(w / np.where(scale > 0, scale, 1)[:, None]).astype(np.int8).tobytes())


def folded(name):
    """A convolution's kernel, one row per output, and bias with its normalisation applied."""
    w, n = (
        state[f"{name}.0.weight"].astype(np.float64),
        {k: state[f"{name}.1.{k}"].astype(np.float64) for k in ("weight", "bias", "running_mean", "running_var")},
    )
    scale = n["weight"] / np.sqrt(n["running_var"] + 0.001)
    return w.reshape(len(w), -1) * scale[:, None], n["bias"] - n["running_mean"] * scale


def layer(w, b):
    matrix(w)
    vector(b)


layer(*folded("model.features.0"))
for i in range(1, 16):
    block = f"model.features.{i}.block"
    parts = sorted({k[len(block) + 1 :].split(".")[0] for k in state if k.startswith(block + ".")})
    squeeze = any("conc_se" in k for k in state if k.startswith(block + "."))
    steps = [f"{block}.{p}" for p in parts]
    if len(parts) == 2 + squeeze:  # the first block doesn't widen
        depthwise = steps[0]
    else:
        layer(*folded(steps[0]))
        depthwise = steps[1]
    w, b = folded(depthwise)
    vector(w), vector(b)
    if squeeze:
        for fc in ("fc1", "fc2"):
            name = f"{steps[-2]}.conc_se_layers.0.{fc}"
            layer(state[name + ".weight"], state[name + ".bias"])
    layer(*folded(steps[-1]))
layer(*folded("model.features.16"))
layer(state["seq_model.0.weight"], state["seq_model.0.bias"])
for i in range(2):
    attention, feed = f"seq_model.1.layers.{i}.0", f"seq_model.1.layers.{i}.1.net"
    vector(state[attention + ".norm.gamma"])
    matrix(state[attention + ".to_qkv.weight"])
    layer(state[attention + ".to_gates.weight"], state[attention + ".to_gates.bias"])
    matrix(state[attention + ".to_out.0.weight"])
    vector(state[feed + ".0.gamma"])
    layer(state[feed + ".1.weight"], state[feed + ".1.bias"])
    layer(state[feed + ".4.weight"], state[feed + ".4.bias"])
vector(state["seq_model.1.norm.gamma"])
layer(state["strong_head.weight"], state["strong_head.bias"])
target.write_bytes(out)
print(f"{target}: {len(out)} bytes, SHA-256 {hashlib.sha256(out).hexdigest()}")
