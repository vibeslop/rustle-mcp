"""Averages two trainings of the letter model, one begun from the other.

    python average.py FIRST/ema.pt SECOND/ema.pt SHARE OUT.pt

SHARE is how much of the second goes in. The first hears clean speech best and the second, trained
with louder music, hears through it; 0.6 of the second kept both, and was better than either.
It only works when the second began from the first: other weights have nothing in common to average.
"""

import sys

import torch

first, second = (torch.load(p, map_location="cpu") for p in sys.argv[1:3])
share = float(sys.argv[3])
torch.save(
    {k: ((1 - share) * v.float() + share * second[k].float()).to(v.dtype) if v.is_floating_point() else second[k] for k, v in first.items()},
    sys.argv[4],
)
