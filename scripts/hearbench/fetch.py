"""Downloads the benchmark's clips into a work folder outside the repository.

    python fetch.py <work> [set]     # 0 to 3 take different sound effects; 3 also takes
                                     # other music, and 25 readers rather than one
"""
import collections
import concurrent.futures
import csv
import io
import pathlib
import re
import sys
import tarfile
import time
import urllib.error
import urllib.request

work, part = pathlib.Path(sys.argv[1]), int(sys.argv[2]) if len(sys.argv) > 2 else 0
ESC = "https://raw.githubusercontent.com/karolpiczak/ESC-50/master/"
COMMONS = "https://upload.wikimedia.org/wikipedia/commons/"
CLASSES = """dog rooster crying_baby sneezing clapping coughing door_wood_knock church_bells siren car_horn glass_breaking
laughing cat crow chainsaw helicopter rain clock_alarm footsteps train vacuum_cleaner keyboard_typing thunderstorm engine""".split()
MUSIC = {  # public domain, CC BY or CC BY-SA, as each file's page on Wikimedia Commons says
    "anthem.ogg": "f/f3/Anthem_of_Europe_%28US_Navy_instrumental_short_version%29.ogg", "bless.ogg": "b/b9/10_Bless.ogg",
    "aitech.mp3": "3/3b/Aitech_%28ISRC_USUAN1100336%29.mp3", "amouth.ogg": "5/5f/Amouth_-_City_of_Gold.ogg",
    "blueaces.mp3": "4/4d/America_-_Blue_Aces_-_United_States_Air_Force_Heritage_of_America_Band.mp3",
    "cloud.ogg": "7/73/01_Cloudrunners_%28Gods_of_The_Storm%29.ogg", "arkansas.ogg": "f/f0/Arkansas_Traveler.ogg",
    "brejeiro.oga": "3/34/%22Brejeiro%22_%281914%29%2C_by_Ernesto_Nazareth.oga",
}
OTHER_MUSIC = {  # CC0, CC BY or CC BY-SA, likewise
    "quartet.ogg": "a/ac/Becerra_string_quartet_4_-_1allegro.ogg", "guitar.ogg": "b/bf/Jason_Shaw_-_SOLO_ACOUSTIC_GUITAR.ogg",
    "ambient.oga": "3/3e/Alex-Productions_-_Deep_%28Dark_Ambient_Background_music%29.oga", "lofi.ogg": "a/ad/Raspberrymusic_-_Lofi_Hip_Hop_Upbeat.ogg",
    "techno.ogg": "8/8c/MJ-PIA_-_Solarity_%28Acid-Techno%29.ogg", "reggae.mp3": "3/38/Tea_Roots_%28ISRC_USUAN1100472%29.mp3",
    "jazz.mp3": "7/7c/Fake_Jazz_Trio_%28Antti_Luode%29.mp3", "pop.ogg": "3/35/Loyalty_Freak_Music_-_04_-_Static_Shoes.ogg",
}


def get(url, to=None):
    if to and to.exists():
        return
    request = urllib.request.Request(url, headers={"User-Agent": "hearbench/1.0 (audio benchmark)"})
    for wait in (15, 30, 60, None):
        try:
            data = urllib.request.urlopen(request, timeout=120).read()
            break
        except urllib.error.HTTPError as e:
            if e.code != 429 or wait is None:
                raise
            wait = int(e.headers.get("Retry-After") or wait)
            print(f"{url.split('/')[2]} asks for a pause of {wait} s", flush=True)
            time.sleep(wait)
    if not to:
        return data.decode()
    to.parent.mkdir(parents=True, exist_ok=True)
    to.write_bytes(data)


# ESC-50 as a whole is CC BY-NC, but its LICENSE names each clip's own: only CC0 and CC BY.
licence = dict(re.findall(r"- \[(\d-\d+-[A-Z])\.ogg\].*\[(CC[^\]]*)\]", get(ESC + "LICENSE")))
clips = collections.defaultdict(list)
for row in csv.DictReader(io.StringIO(get(ESC + "meta/esc50.csv"))):
    if row["category"] in CLASSES and licence.get("-".join(row["filename"].split("-")[:3])) in ("CC0", "CC-BY"):
        clips[row["category"]].append(row["filename"])
chosen = []
for c, files in clips.items():
    # The number after the first dash is the recording a clip was cut from.
    before = {f.split("-")[1] for f in files[: 8 * part]}
    chosen += [(c, f) for f in files[8 * part : 8 * part + 8] if part < 3 or f.split("-")[1] not in before]
get(ESC + "LICENSE", work / "clips/ESC-50-LICENSE")
(work / "files.txt").write_text("\n".join(f"{c}:{f}" for c, f in chosen))
with concurrent.futures.ThreadPoolExecutor(12) as pool:
    list(pool.map(lambda f: get(f"{ESC}audio/{f}", work / "clips/esc" / f), [f for _, f in chosen]))
for name, path in (OTHER_MUSIC if part == 3 else MUSIC).items():
    get(COMMONS + path, work / "clips/music" / name)
    time.sleep(1)
# LibriSpeech, CC BY 4.0: 73 utterances by reader 1272, or three by each of 25 others.
if part == 3:
    archive = work / "clips/dev-clean-2.tar.gz"
    get("https://www.openslr.org/resources/31/dev-clean-2.tar.gz", archive)
    taken = collections.Counter({"1272": 3})
    with tarfile.open(archive) as tar:
        for m in sorted(tar.getmembers(), key=lambda m: m.name):
            reader = m.name.split("/")[2] if m.name.endswith(".flac") else None
            if reader and taken[reader] < 3:
                taken[reader] += 1
                to = work / "clips/speech" / pathlib.Path(m.name).name
                to.parent.mkdir(exist_ok=True)
                to.write_bytes(tar.extractfile(m).read())
else:
    get("https://huggingface.co/datasets/hf-internal-testing/librispeech_asr_dummy/resolve/main/clean/validation-00000-of-00001.parquet",
        work / "clips/clean/validation-00000-of-00001.parquet")
