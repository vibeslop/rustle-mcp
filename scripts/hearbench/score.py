"""Score detected events against the known times in a set of scenes.

    python score.py <work> --events file.json

A sound counts as found when events with a fitting label cover at least half of it and at
least half of those events' time falls on it (half a second of slack). An event is a false
alarm when its label fits nothing in the scene.
"""
import argparse
import json
import pathlib
import re

import numpy as np

GAP = 1.0
# AudioSet labels that are right for each class, its parents included.
FITS = {
    "dog": "Dog|Bark|Bow-wow|Yip|Growling|Howl|Whimper|Animal|Domestic|Canidae|Pant",
    "rooster": "Rooster|Crowing|Chicken|Fowl|Livestock|Animal|Cluck|Bird|Squawk|Turkey|Gobble",
    "crying_baby": "Baby cry|Crying|Sob|Wail|Whimper$|Babbling|Child|Human|Screaming|Groan",
    "sneezing": "Sneez|Respiratory|Human|Cough|Sniff|Gasp",
    "clapping": "Clapping|Applause|Hands|Crowd|Cheering|Human group",
    "coughing": "Cough|Throat clearing|Respiratory|Human|Hiccup|Grunt",
    "door_wood_knock": "Knock|Door|Tap$|Thump|Wood$|Wood block|Generic impact|Thunk|Whack|Hammer|Bang",
    "church_bells": "bell|Bell|Change ringing|Chime|Dong|Ding|Clang|Gong",
    "siren": "[Ss]iren|Emergency vehicle|Vehicle|Police|Ambulance|Alarm|Alert|Wail, moan",
    "car_horn": "horn|Honk|Toot|Vehicle|Car$|Alarm|Beep|Traffic",
    "glass_breaking": "Glass|Shatter|Breaking|Smash|Crockery|Chink|Clatter|Dishes|Crash",
    "laughing": "[Ll]augh|Giggl|Chuckle|Snicker|Human|Babbling|Child",
    "cat": "Cat$|Meow|Caterwaul|Purr|Domestic|Animal|Hiss",
    "crow": "Crow$|Caw|Bird|Animal|Wild animals|Squawk",
    "chainsaw": "Chainsaw|Engine|Power tool|Tools|Power saw|Lawn mower|Light engine|Medium engine|Sawing|Vehicle|Motorcycle|Mechanisms|Accelerating|Idling",
    "helicopter": "Helicopter|Aircraft|Propeller|Vehicle|Engine|Mechanisms",
    "rain": "Rain|Water$|Patter|Thunderstorm|Noise|Stream|Waterfall|Shower|Drip|White noise|Pink noise",
    "clock_alarm": "[Aa]larm|Beep|Buzzer|Clock|Alert|Telephone|Ringtone|Ring|Bleep|Reversing|Tick",
    "footsteps": "footsteps|Walk|Run|Human loco|Stomp|Shuffle|Tap$|Crunch|Clip-clop|Stairs|Surface contact|Thump|Rustle|Rustling",
    "train": "Train|Rail|Subway|Vehicle|Clickety|Steam|Whistle",
    "vacuum_cleaner": "Vacuum|Mechanisms|Mechanical fan|Hair dryer|Engine|Noise|Hum$|Whir|Blender|Tools|Power tool|Domestic",
    "keyboard_typing": "[Kk]eyboard|Typing|Typewriter|Mouse|Click|Tap$|Writing",
    "thunderstorm": "Thunder|Rain|Rumble|Boom|Explosion|Water$|Eruption",
    "engine": "[Ee]ngine|Vehicle|Car$|Truck|Bus$|Motor|Idling|Accelerating|Tractor|Mechanisms|Hum$|Lawn mower",
    "speech": "[Ss]peech|Narration|Conversation|Human voice|Human sounds",
}
MUSIC = re.compile(r"[Mm]usic|[Gg]uitar|Piano|Orchestra|Drum|drum|Cymbal|Hi-hat|Brass|Trumpet|Trombone|French horn|[Ss]tring|Violin|Cello|Double bass|Flute|Saxophone|Clarinet|Harp|Harmonica|Accordion|Bagpipes|Banjo|Mandolin|Ukulele|[Oo]rgan|Synthesizer|Sampler|Percussion|Timpani|Techno|Electronic|Jazz|Blues|Rock|Disco|Country|Bluegrass|Reggae|Ska|Funk|Opera|Song|Swing|Singing|singing|Choir|Chorus|Strum|Zither|Sitar|Keyboard \(musical\)|Glockenspiel|Marimba|Vibraphone|Tambourine|Maraca|Wood block|Rimshot|Trance|House|Dubstep|Grunge|Punk|Metal|metal|Folk|Theremin|Pizzicato|Electronica|Rapping|Humming|Mantra|Chant|Tubular|Bowed|Wind instrument|Didgeridoo|Steelpan|Tabla|Bell$")
# Labels that say nothing a model could act on, or describe the room.
SKIP = re.compile(r"^(Inside|Outside|Silence|Sound effect|Background noise|Unknown sound|Other sourceless|Environmental noise|Channel, env|Generic impact|Surface contact|Sound equipment|Sound reproduction|Effects unit|Echo|Reverberation|Field recording|Microphone|Noise|Static|Mechanisms|Human sounds|Human voice|Human group|Domestic sounds|Harmonic|Sidetone|Brief tone|Tape hiss|Hum|Radio|Television|Cacophony|Distortion|Vibration|Throbbing|Sound effect|Deformable|Liquid|Sine wave|Mains hum|Wild animals|Digestive|Hands|Audio logo)")


def fits(name, label):
    if name == "music":
        return bool(MUSIC.search(label))
    if name == "speech" and re.search("Whispering|Shout|Chatter|Babbling|Laughter", label):
        return True
    return bool(re.search(FITS[name], label, re.I))


def merge(spans, gap=GAP):
    out = []
    for a, b in sorted(spans):
        if out and a - out[-1][1] < gap:
            out[-1][1] = max(out[-1][1], b)
        else:
            out.append([a, b])
    return out


def judge(truth, found, minutes):
    """Totals over all scenes: a row per true sound, and false alarms per minute."""
    rows, false = [], 0
    for scene, sounds in truth.items():
        names = {s["name"] for s in sounds}
        alarms = {}
        for label, a, b in found.get(scene, []):
            if not SKIP.search(label) and not any(fits(n, label) for n in names):
                alarms.setdefault(label, []).append((a, b))
        # Several labels for one wrong idea (Vehicle, Car, Engine) at one moment count once.
        false += len(merge([x for v in alarms.values() for x in v]))
        kind = scene.split("-")[0]
        for s in sounds:
            mine = merge([(a, b) for l, a, b in found.get(scene, []) if fits(s["name"], l) and not re.match("Human (sounds|voice)|Animal$|Mechanisms", l)])
            near = [(a, b) for a, b in mine if min(b, s["end"]) > max(a, s["start"])]
            row = {"kind": kind, "name": s["name"], "db": s["db"], "heard": bool(near), "found": False}
            if near:
                cover = sum(min(b, s["end"]) - max(a, s["start"]) for a, b in near)
                inside = sum(max(0, min(b, s["end"] + 0.5) - max(a, s["start"] - 0.5)) for a, b in near)
                # The same class elsewhere in the scene is not this event's mistake.
                other = sum(max(0, min(b, o["end"]) - max(a, o["start"])) for a, b in near for o in sounds if o is not s and o["name"] == s["name"])
                total = sum(b - a for a, b in near) - other
                row["found"] = cover >= 0.5 * (s["end"] - s["start"]) and inside >= 0.5 * total
                row["on"], row["off"] = 1000 * (near[0][0] - s["start"]), 1000 * (near[-1][1] - s["end"])
            rows.append(row)
    return rows, false / minutes


def summary(rows, false):
    def share(group):
        return 100 * np.mean([r["found"] for r in group]) if group else float("nan")

    by = {k: share([r for r in rows if r["kind"] == k]) for k in ("apart", "pair", "crowd", "film")}
    quiet = share([r for r in rows if r["db"] <= -8])
    on, off = (np.abs([r[k] for r in rows if r["found"]]) for k in ("on", "off"))
    times = f"{np.median(on):7.0f} {np.percentile(on, 90):6.0f} {np.median(off):7.0f}" if len(on) else "      -      -       -"
    return (f"{share(rows):5.0f} {100 * np.mean([r['heard'] for r in rows]):6.0f} {by['apart']:6.0f} {by['pair']:5.0f} {by['crowd']:6.0f} {by['film']:5.0f} {quiet:6.0f} "
            f"{false:7.1f} {times}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("work", type=pathlib.Path)
    parser.add_argument("--events", type=pathlib.Path, required=True)
    args = parser.parse_args()
    truth = json.loads((args.work / "truth.json").read_text())
    events = json.loads(args.events.read_text())
    minutes = len(truth) * 20 / 60
    print("events  found  heard  apart  pair  crowd  film  quiet false/m  on p50 p90 ms off p50")
    for group in ("all", "likely"):
        kept = {
            scene: [(e["label"].capitalize(), e["start"], e["end"]) for e in rows if group == "all" or e["likely"]]
            for scene, rows in events.items()
        }
        print(f"{group:7}", summary(*judge(truth, kept, minutes)))


if __name__ == "__main__":
    main()
