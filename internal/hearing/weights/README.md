# Sound and speech models

`SHA256SUMS` covers the five weight files and five text tables embedded in Rustle. Run `shasum -a 256 -c SHA256SUMS` in this directory to check them.

## Sound detection

`master.bin` is Rustle's Soundmaster model, fine-tuned from [CED-Mini](https://huggingface.co/mispeech/ced-mini). Rustle scores 527 AudioSet labels and 542 more specific names every 160 ms. `scripts/hearing/pack_master.py` exports the averaged weights at step 53,459 with 8-bit matrices.

`kinds.bin` groups these scores into 139 kinds of sound. The classifier and the thresholds in `bars.txt` come from an earlier checkpoint. Treat confidence as a ranking. A question mark marks a tentative label.

`fmn10.bin` helps locate starts and stops. It scores 447 labels every 40 ms. `scripts/hearing/fine.py` checks the source file, folds batch normalization into the convolutions and stores the matrices at 8 bits.

`labels.txt`, `master-names.txt` and `fine-labels.txt` give the output order. `sounds.txt` groups labels for display.

Rustle can also link repeated sounds within a recording by comparing changes in their spectra. That comparison uses no class labels, filenames or library of recordings. A match alone cannot identify what made the sound.

## Speech and speakers

`letters.bin` predicts speech sounds in a shared Latin alphabet every 40 ms. `voices.bin` helps tell speakers apart within a recording. The two models use 4-bit matrices. `scripts/hearing/pack_ears.py` and `scripts/hearing/pack_voices.py` export the weights and test fixtures.

## Sources and licenses

- Rustle fine-tuned [CED-Mini](https://huggingface.co/mispeech/ced-mini) and quantized the result as `master.bin`. [CED-Small](https://huggingface.co/mispeech/ced-small) and [CED-Tiny](https://huggingface.co/mispeech/ced-tiny) provided training targets. `labels.txt` follows the CED class order. Copyright 2023 Xiaomi Corporation and The HuggingFace Inc. team. [Apache License 2.0](LICENSE).
- `fmn10.bin` is a quantized version of `fmn10+tf-256_strong.pt` from [EfficientSED v0.0.1](https://github.com/theMoro/EfficientSED/releases/tag/v0.0.1). Rustle folded batch normalization into the convolutions. Copyright 2024 Florian Schmid. [MIT license](LICENSE-fmn10).
- Google Inc. published the [AudioSet dataset](https://research.google.com/audioset/download.html) and [strong labels](https://research.google.com/audioset/download_strong.html) under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). Rustle shortens some names and groups related labels. The [AudioSet ontology](https://github.com/audioset/ontology) and the label text adapted from it in `labels.txt`, `fine-labels.txt` and `sounds.txt` are available under [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).
