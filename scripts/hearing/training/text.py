"""What a small model should write: the sounds of any language in one plain alphabet, a-z, with tone marks where tone changes the word."""

import re
import unicodedata as u
from functools import cache

import pykakasi
import uroman
from pypinyin import Style, pinyin

_k = pykakasi.kakasi()
_u = uroman.Uroman()
TONAL = {"zh", "vi"}
MARKS = "\u0300\u0301\u0302\u0303\u0304\u0306\u0309\u030c\u031b\u0323"
ISO = dict(
    hi="hin",
    ru="rus",
    ar="ara",
    ko="kor",
    th="tha",
    en="eng",
    es="spa",
    fr="fra",
    de="deu",
    tr="tur",
    id="ind",
    sw="swh",
    pl="pol",
    uk="ukr",
    bg="bul",
    sr="srp",
    mk="mkd",
    be="bel",
    kk="kaz",
    ky="kir",
    mn="mon",
    tg="tgk",
    he="heb",
    iw="heb",
    fa="fas",
    ur="urd",
    ps="pus",
    ka="kat",
    hy="hye",
    el="ell",
    am="amh",
    bn="ben",
    ta="tam",
    te="tel",
    mr="mar",
    gu="guj",
    pa="pan",
    kn="kan",
    ml="mal",
    ne="nep",
    my="mya",
    km="khm",
    lo="lao",
    sd="snd",
)


def clean(l, s):
    if re.search(r"[\[\]<>{}♪♫@#=_*|\\]|https?:", s) or any(u.category(c) == "Nd" for c in s):
        return None
    s = re.sub(r"\([^)]*\)", " ", u.normalize("NFKC", s)).lower().replace("\u2019", "'")
    s = "".join(c if u.category(c)[0] in "LM" or c in "'ー\u200c\u200d" else " " for c in s)
    s = " ".join(s.split())
    return s if sum(c.isalpha() for c in s) >= 4 else None


@cache
def english():
    import espeakng_loader as el
    from phonemizer.backend import EspeakBackend
    from phonemizer.backend.espeak.wrapper import EspeakWrapper

    EspeakWrapper.set_library(el.get_library_path())
    EspeakWrapper.set_data_path(el.get_data_path())
    return EspeakBackend("en-us", preserve_punctuation=False, with_stress=False, language_switch="remove-flags")


# Longest first. Vowels as most of the alphabet's languages write them.
M = [
    ("tʃ", "ch"),
    ("dʒ", "j"),
    ("aɪ", "ai"),
    ("eɪ", "ei"),
    ("ɔɪ", "oi"),
    ("aʊ", "au"),
    ("oʊ", "ou"),
    ("əʊ", "ou"),
    ("ɑ̃", "an"),
    ("ɔ̃", "on"),
    ("ɛ̃", "in"),
    ("œ̃", "un"),
    ("ɐ̃", "an"),
    ("ʃ", "sh"),
    ("ʒ", "zh"),
    ("θ", "th"),
    ("ð", "dh"),
    ("ŋ", "ng"),
    ("ɲ", "ny"),
    ("ɹ", "r"),
    ("ʁ", "r"),
    ("ɾ", "t"),
    ("ɡ", "g"),
    ("j", "y"),
    ("ɥ", "w"),
    ("ʌ", "a"),
    ("ɑ", "o"),
    ("ɒ", "o"),
    ("ɔ", "o"),
    ("æ", "a"),
    ("ɐ", "a"),
    ("ə", "e"),
    ("ɚ", "er"),
    ("ɜ", "er"),
    ("ɛ", "e"),
    ("ɪ", "i"),
    ("ᵻ", "i"),
    ("ʊ", "u"),
    ("ø", "eu"),
    ("œ", "eu"),
    ("y", "u"),
    ("ʔ", ""),
    ("ː", ""),
    ("ˈ", ""),
    ("ˌ", ""),
]
R = re.compile("|".join(re.escape(a) for a, _ in sorted(M, key=lambda p: -len(p[0]))))
D = dict(M)


def plain(t):
    t = re.sub("ɜːɹ|ɜː|ɚɹ|ɝ", "er", t)
    t = R.sub(lambda m: D[m[0]], t)
    return " ".join(re.sub(r"[^a-z' ]", "", u.normalize("NFKD", t).lower()).split())


@cache
def hebrew():
    import os

    import onnxruntime as o
    from phonikud_onnx import Phonikud

    a = o.SessionOptions()
    a.intra_op_num_threads = 1
    return Phonikud.from_session(
        o.InferenceSession(os.environ.get("EARS", "/content/ears") + "/phonikud.onnx", a, providers=["CPUExecutionProvider"])
    )


def shared(l, s):
    if l == "en":
        return plain(english().phonemize([s], strip=True)[0]) or None
    if l == "he":
        from phonikud import phonemize

        return plain(re.sub("χ", "kh", phonemize(hebrew().add_diacritics(s)))) or None
    if l == "zh" and any("CJK" in u.name(c, "") for c in s):
        s = " ".join(x[0] for x in pinyin(s, style=Style.TONE, errors="ignore"))
    elif l == "ja":
        s = " ".join(x["hepburn"] for x in _k.convert(s))
    if l in TONAL:
        r = "".join(c for c in u.normalize("NFD", s.replace("đ", "d").replace("ü", "v")) if c in MARKS or c in "abcdefghijklmnopqrstuvwxyz' ")
    else:
        if l == "ar":
            s = "".join(c for c in s if u.category(c) != "Mn" and c != "ـ")
        r = re.sub(r"[^a-z' ]", "", u.normalize("NFKD", _u.romanize_string(u.normalize("NFC", s), lcode=ISO.get(l))).lower())
    return " ".join(r.split()) or None
