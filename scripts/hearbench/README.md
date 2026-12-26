# Test sound detection

Run these commands from the repository root. Choose a new work folder outside the checkout for each set. The recordings stay there.

    work=$(mktemp -d)
    uv venv --python 3.12 "$work/venv"
    . "$work/venv/bin/activate"
    uv pip install numpy soundfile librosa pyarrow
    python scripts/hearbench/fetch.py "$work" 3
    python scripts/hearbench/mix.py "$work" 31
    go run ./scripts/hearbench "$work" > "$work/listen.json"
    python scripts/hearbench/score.py "$work" --events "$work/listen.json"

Each set has 40 scenes of 20 seconds. The scenes contain separate sounds, pairs, four sounds at once, or speech over music and an effect. The detector reads the audio. Only the scorer reads `truth.json`.

The scorer reports all detections and the subset marked likely. It accepts related labels, so a match can be broader than the exact source. A match must cover at least half the sound and spend at least half its time within half a second of that sound. Timing errors are in milliseconds. False alarms count labels that fit nothing in the scene.

The recordings come from ESC-50, LibriSpeech and Wikimedia Commons. `fetch.py` selects CC0 and CC BY effects and lists the music sources. Sets 0 and 1 helped tune the earlier detector. Sets 0 through 2 share music and a reader. Set 3 uses other music and readers.
