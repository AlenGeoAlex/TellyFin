"""TellyFin's name parser: guessit, taught TellyFin's patterns, behind a JSON-lines protocol.

Started once by the Go side and kept running. Each stdin line is a request,
    {"id": 1, "name": "Silo.S02E04.1080p.mkv", "caption": "..."}
and each stdout line the answer with the same id,
    {"id": 1, "result": {...}}   or   {"id": 1, "error": "..."}
The first line written is {"ready": true}, once guessit has loaded.
"""
import copy
import json
import re
import sys
import unicodedata
from pathlib import Path

import guessit as G
from guessit.rules import rebulk_builder

# --- Teaching guessit, part 1: data in its config -------------------------------------------

_defaults = json.loads((Path(G.__file__).parent / "config/options.json").read_text())
_adv = copy.deepcopy(_defaults["advanced_config"])
# Language names and the short forms channels use, keyed by ISO 639-3.
_adv["language"]["synonyms"].update({
    "mal": ["mal", "mala", "malayalam"], "tam": ["tam", "tamil"], "tel": ["tel", "telugu"],
    "hin": ["hin", "hindi"], "kan": ["kan", "kannada"], "kor": ["kor", "korean"],
    "jpn": ["jap", "jpn", "japanese"], "ben": ["ben", "bengali"], "mar": ["mar", "marathi"],
})
# "Deluxe" alone is usually part of a title ("Super Deluxe"), not an edition.
_adv["edition"]["edition"]["Deluxe"].pop("string", None)

OPTIONS = {
    "advanced_config": _adv,
    # Only languages TellyFin's channels use: every extra one is a chance to misread a title,
    # e.g. "ar" turns "Star" into subtitles, "it" eats the film "It".
    "allowed_languages": ["ml", "ta", "te", "hi", "kn", "bn", "mr", "en", "ja", "ko", "zh", "mul"],
}


# --- Teaching guessit, part 2: a rule --------------------------------------------------------

def _rules(config):
    rb = rebulk_builder(config)
    # A channel tag at the start ("@SY_MS.", "@FCA ", "www.site.com - ") is labelled, never the title.
    rb.regex(r"^@\w+[\s._-]*", r"^www\.[\w.-]+\s*-\s*", name="channel", private=False)
    return rb


G.api.default_api.configure(OPTIONS, rules_builder=_rules, force=True)


# --- Cleaning names before guessit sees them ------------------------------------------------

_SPACES = re.compile(r"[\s\u00a0\u2000-\u200b\u202f]+")       # newlines, tabs, non-breaking spaces
_LEADING_JUNK = re.compile(r"^[\s._-]+")                       # "_Kombuseevi_2025..."
_BR = re.compile(r"(?<=[\s._\-\[(])(?:BR|Br)(?=[\s._\-\])]|$)")  # "720p.BR" is BluRay, not Brazil
_LEADING_EPISODE = re.compile(r"^(S\d{1,2}\s?E\d{1,3})[\s._-]+(.+?)(\.\w{2,4})?$", re.I)
_TRUNCATED = re.compile(r"\.\.\.|…")
_LOOKS_LIKE_NAME = re.compile(r"\b(19|20)\d\d\b|\bS\d{1,2}\s?E\d{1,3}\b|\b\d{3,4}p\b", re.I)


def clean(name):
    name = "".join(" " if unicodedata.category(c) == "So" else c for c in name)  # emoji, ©, ®
    name = _SPACES.sub(" ", name).strip()
    name = name.replace("#", "")  # caption hashtags: "#S01E05 #Malayalam"
    if name.count("_") > name.count(".") + name.count(" "):
        # Underscore-separated names: guessit reads them less reliably than dotted ones
        # ("Crime_302_2026_Malayalam_DS4K" loses the language, "@WMR_Aasai" loses the title).
        name = name.replace("_", ".")
    name = _LEADING_JUNK.sub("", name)
    name = _BR.sub("BluRay", name)
    m = _LEADING_EPISODE.match(name)
    if m:  # "S01E03 Francesca Next Door 2026 1080p.mkv": put the episode after the title
        name = f"{m.group(2)} {m.group(1)}{m.group(3) or ''}"
    return name


def pick(name, caption):
    """Uses the caption when the file name is missing, cut short ("Harry.Potter.And.The...H.265"),
    or not a release name, and the caption's first line looks like one."""
    first = (caption or "").strip().split("\n", 1)[0]
    caption_ok = bool(_LOOKS_LIKE_NAME.search(first))
    if caption_ok and (not name or _TRUNCATED.search(name) or not _LOOKS_LIKE_NAME.search(name)):
        return first, "caption"
    return name or first, "name"


# --- Parsing ---------------------------------------------------------------------------------

def _list(v):
    if v is None:
        return []
    return v if isinstance(v, list) else [v]


# Language words found as whole words when guessit labels none (it misses some, e.g.
# "Crime.302.2026.Malayalam.DS4K.1080p.MMAX"). Built from the synonyms taught above.
_LANG_WORDS = {w: code for code, words in {
    "ml": ["malayalam", "mala"], "ta": ["tamil"], "te": ["telugu"], "hi": ["hindi"],
    "kn": ["kannada"], "bn": ["bengali"], "mr": ["marathi"], "ko": ["korean"],
    "ja": ["japanese"], "en": ["english"],
}.items() for w in words}
_WORDS = re.compile(r"[A-Za-z]+")


def _guess(text):
    cleaned = clean(text)
    r = G.guessit(cleaned, OPTIONS)
    if not r.get("title") and cleaned.startswith("@") and "_" in cleaned:
        # "@WMR_Aasai.1995": the tag ends at the underscore, so the title is not swallowed.
        r = G.guessit(cleaned.replace("_", ".", 1), OPTIONS)
    return r, cleaned


def parse(name, caption=""):
    text, used = pick(name, caption)
    r, cleaned = _guess(text)
    episodes = [e for e in _list(r.get("episode")) if isinstance(e, int)]
    seasons = [s for s in _list(r.get("season")) if isinstance(s, int)]
    return {
        "used": used,
        "kind": "episode" if r.get("type") == "episode" else "movie",
        "title": r.get("title", ""),
        "year": r.get("year") if isinstance(r.get("year"), int) else 0,
        "season": seasons[0] if seasons else 0,
        "episodes": episodes,
        "episode_title": str(r.get("episode_title", "")),
        "resolution": str(r.get("screen_size", "")),
        "codec": str(r.get("video_codec", "")),
        "source": str(r.get("source", "")),
        "languages": sorted({str(lang) for lang in _list(r.get("language"))}
                            or {_LANG_WORDS[w.lower()] for w in _WORDS.findall(cleaned) if w.lower() in _LANG_WORDS}),
        "group": str(r.get("release_group", "")),
    }


def main():
    print(json.dumps({"ready": True}), flush=True)
    for line in sys.stdin:
        req = {}
        try:
            req = json.loads(line)
            out = {"id": req["id"], "result": parse(req.get("name", ""), req.get("caption", ""))}
        except Exception as e:  # one bad name must never stop the process
            out = {"id": req.get("id"), "error": f"{type(e).__name__}: {e}"}
        print(json.dumps(out, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    main()
