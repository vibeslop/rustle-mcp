from pathlib import Path


def recordings(root, split, only=(), hold=()):
    """Select language-source-split files before either trainer opens the audio."""
    for index in sorted((Path(root) / "data").glob(f"*-{split}.json")):
        language, source, _ = index.stem.rsplit("-", 2)
        if source == "mix" or (only and language not in only):
            continue
        if split == "train" and language in hold:
            continue
        yield str(index)
