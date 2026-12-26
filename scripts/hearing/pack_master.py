"""Pack the single-pass Soundmaster checkpoint for the Go reader."""

import argparse
import io
from pathlib import Path

import torch


def pack(checkpoint):
    state = torch.load(checkpoint, map_location="cpu", weights_only=True)["ema"]
    if ("gate" in state or state["out.bias"].numel() != 527 or
            state["mix.4.bias"].numel() != 542 or "blocks.12.norm1.bias" in state):
        raise ValueError("Expected the 12-block single-pass Soundmaster checkpoint")
    out = io.BytesIO()

    def vector(key):
        out.write(state[key].float().numpy().astype("<f4").tobytes())

    def norm(key):
        vector(key + ".weight")
        vector(key + ".bias")

    def matrix(key):
        # Quantize against the exact per-row float32 scales Rustle will read.
        weights = state[key + ".weight"].flatten(1).double()
        scale = (weights.abs().amax(1) / 127).float()
        scale[scale == 0] = 1
        values = torch.round(weights / scale[:, None]).clamp(-127, 127)
        out.write(scale.numpy().astype("<f4").tobytes())
        out.write(values.to(torch.int8).numpy().tobytes())
        vector(key + ".bias")

    norm("bn")
    vector("bn.running_mean")
    vector("bn.running_var")
    matrix("emb")
    vector("tp")
    vector("fp")
    for i in range(12):
        block = f"blocks.{i}."
        norm(block + "norm1")
        matrix(block + "qkv")
        matrix(block + "proj")
        norm(block + "norm2")
        matrix(block + "fc1")
        matrix(block + "fc2")
    norm("norm")
    norm("on")
    matrix("out")
    norm("mix.0")
    matrix("mix.1")
    matrix("mix.4")
    return out.getvalue()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkpoint", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    args.output.write_bytes(pack(args.checkpoint))
