"""The library scanner: walks the music folder and describes every audio file the way the server needs it.

    uv run python scan.py /path/to/music [--names tags|folders] [--db cache/features.sqlite]   (prints a summary)

Each file becomes a row: its path under the music folder (forward slashes), size and modification time, and artist,
album, year, kind (Album, EP, Single, Live, Compilation, Demo), disc, track number, title and genres. Two ways to name
things (SCAN_NAMES):

  tags     (default) the files' tags (album artist, album, date, title, track and disc numbers, genres), with the
           folder and file names where a tag is missing. An album is a folder (a "CD 1" folder below counts as its
           album's).
  folders  the folder layout alone, for a library organized as Artist/YYYY Album/NN - Title.ext (optionally with
           grouping folders like "EPs" or "Live Albums", and "CD 1" folders): artist, album, year, kind, disc, track
           and title come from the names, only genres from the tags. These are the same rules as the music intake
           that keeps such a library, so its catalog and the scanner agree.

Tags are read once per file: rows are cached in the analyzer's database (table `files`) by path, size and time.
Files changed in the last SETTLE seconds are left for the next scan (they may still be copying).
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sqlite3
import time
from collections import Counter
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path

AUDIO = {".mp3", ".m4a", ".mp4", ".flac", ".ogg", ".oga", ".opus"}
SETTLE = 60
NAMES = ("tags", "folders")

CACHE = """
CREATE TABLE IF NOT EXISTS files (
  path   TEXT PRIMARY KEY,   -- under the music folder, forward slashes
  size   INTEGER NOT NULL,
  mtime  TEXT NOT NULL,
  tags   TEXT NOT NULL       -- JSON: what the file's tags say (see read_tags)
);
"""

# ---------------------------------------------------------------- names (the music intake's rules)

# Top-level folders that are never artists, and folders inside albums that hold pictures, not discs.
EXCLUDED_TOP = {"_catalog", "_quarantine", "_intake", "system volume information", "$recycle.bin", "#recycle", "@eadir"}
PRESERVED = {n.casefold() for n in ("Covers", "Cover", "Сovers", "Scans", "Scan", "Artwork", "Booklet", "Sleeve",
                                    "Обложки", "Обложка", "Сканы", "info", "tech.info")}
DISC_RE = re.compile(r"(?:CD|Disc|Диск)\s*(\d+|[IVX]+|One|Two|Three|Four|Five|Six)\b", re.I)
_ROMAN = {"I": 1, "II": 2, "III": 3, "IV": 4, "V": 5, "VI": 6}
_WORDS = {"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6}


def system_folder(name: str) -> bool:
    """Dot-folders and the NAS's own (@eaDir, #recycle, #snapshot): never music."""
    return name.startswith((".", "@", "#"))


def disc_of(rel: str) -> int | None:
    """The disc number a path below the album folder starts with ("CD 2/03 - x.mp3" -> 2)."""
    m = DISC_RE.match(rel)
    if not m:
        return None
    tok = m.group(1)
    if tok.isdigit():
        return int(tok)
    return _ROMAN.get(tok.upper()) or _WORDS.get(tok.lower())


def parse_track_name(base: str) -> tuple[int | None, str]:
    """"07 - Title" -> (7, "Title"); anything else is all title."""
    m = re.match(r"^(\d+)[\s.\-_]+(.+)$", base)
    if m:
        return int(m.group(1)), m.group(2).strip()
    return None, base


def parse_album_folder(folder: str, artist: str) -> tuple[int | None, str]:
    """(year, name) from an album folder's name; (None, name) when there's no year in it."""
    f = folder.strip()
    rules = [
        (r"^(\d{4})\s*\(\d{4}\)\s*-?\s*(.+)$", 1, 2),  # "YYYY (YYYY) - Name": the original year wins
        (r"^\[(\d{4})\]\s*-?\s*(.+)$", 1, 2),  # "[YYYY] - Name"
        (r"^(\d{4})\s*-\s*(.+)$", 1, 2),  # "YYYY - Name"
        (r"^(\d{4})\s+(.+)$", 1, 2),  # "YYYY Name"
        (rf"^{re.escape(artist)}\s-\s(\d{{4}})\s-\s(.+)$", 1, 2),  # "Artist - YYYY - Name"
        (rf"^{re.escape(artist)}\s-\s(.+)\s\((\d{{4}})\)$", 2, 1),  # "Artist - Name (YYYY)"
    ]
    for rx, y, n in rules:
        m = re.match(rx, f, re.I)
        if m:
            return int(m.group(y)), m.group(n).strip()
    # "[NN. ]Name (YYYY)[ (Edition)…]"
    m = re.match(r"^(?:\d{1,3}[.)]\s*)?(.+?)\s*\(((?:19|20)\d{2})\)\s*((?:\([^()]+\)\s*)*)$", f, re.I)
    if m:
        name, tail = m.group(1).strip(), m.group(3).strip()
        return int(m.group(2)), f"{name} {tail}" if tail else name
    return None, f


def album_folder(album_path: str) -> str:
    """The album as the library pages show it: the path up to the first folder below the artist's whose name carries
    a year. Bonus discs and box-set parts kept in folders of their own below it ("2016 Ultra/2016 Ultra Tontrager A")
    join their album; an album under grouping folders ("Live Albums/2010 Storm", "Band/Side Project/1989 Album") stays
    its own. Without a year anywhere, the album's own folder."""
    parts = album_path.split("/")
    for i in range(1, len(parts)):
        if parse_album_folder(parts[i], parts[0])[0] is not None:
            return "/".join(parts[:i + 1])
    return album_path


def is_grouping(name: str) -> bool:
    return bool(re.match(r"^\d+\.\s*.+$", name) or name == "Albums" or re.match(
        r"^(Singles?|EPs?|Singles?\s*&\s*EPs?|Compilations?|Demos?|Promos?|Live Albums?|Lives|Reissues?|"
        r"Remastered Albums?|Studio Albums?)$", name, re.I))


def classify_kind(folder: str, grouping: str = "") -> str:
    """Album, EP, Single, Live, Compilation, Demo or Other, from the folder's name and the grouping folder above it."""
    if re.search(r"\s[\[(](?:EP|Single)[\])]\s*$", folder, re.I):
        return "Single" if re.search(r"\(Single\)|\[Single\]", folder, re.I) else "EP"
    if grouping:
        for rx, kind in ((r"Singles?\s*&\s*EPs?", "EP"), (r"^\d+\.\s*Singles?$", "Single"), (r"^\d+\.\s*EPs?$", "EP"),
                         (r"Compilations?", "Compilation"), (r"Live", "Live"), (r"Demos?", "Demo"),
                         (r"Promos?", "Other")):
            if re.search(rx, grouping, re.I):
                return kind
    if re.search(r"\(Live\)|\[Live\]", folder, re.I):
        return "Live"
    if re.search(r"\(Demo\)|\[Demo\]", folder, re.I):
        return "Demo"
    return "Album"


# ---------------------------------------------------------------- walking

@dataclass
class Found:
    path: str  # relative, forward slashes
    full: str
    size: int
    mtime: str
    mtime_s: float


@dataclass
class Result:
    rows: list[dict] = field(default_factory=list)
    recent: int = 0  # files left for the next scan: changed in the last SETTLE seconds
    unreadable: int = 0  # files whose tags couldn't be read (named from their path instead)


def mtime_text(ns: int) -> str:
    """UTC, 100 ns precision, as .NET writes it ("2026-11-16T16:14:19.0556794Z"): what the intake's catalog stores."""
    s, rest = divmod(ns, 1_000_000_000)
    return datetime.fromtimestamp(s, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S") + f".{rest // 100:07d}Z"


def _audio_files(top: str, root: str) -> list[Found]:
    """Every audio file under top (system folders skipped), sorted by path."""
    out = []
    stack = [top]
    while stack:
        d = stack.pop()
        try:
            with os.scandir(d) as it:
                entries = list(it)
        except OSError:
            continue
        for e in entries:
            try:
                if e.is_dir(follow_symlinks=False):
                    if not system_folder(e.name):
                        stack.append(e.path)
                elif os.path.splitext(e.name)[1].lower() in AUDIO and e.is_file():
                    st = e.stat()
                    rel = os.path.relpath(e.path, root).replace(os.sep, "/")
                    out.append(Found(rel, e.path, st.st_size, mtime_text(st.st_mtime_ns), st.st_mtime))
            except OSError:
                continue
    out.sort(key=lambda f: f.path)
    return out


def _subdirs(d: str) -> list[os.DirEntry]:
    try:
        with os.scandir(d) as it:
            return sorted((e for e in it if e.is_dir(follow_symlinks=False)), key=lambda e: e.name)
    except OSError:
        return []


def _has_direct_audio(d: str) -> bool:
    try:
        with os.scandir(d) as it:
            return any(os.path.splitext(e.name)[1].lower() in AUDIO and e.is_file() for e in it)
    except OSError:
        return False


def _is_album_leaf(d: str) -> bool:
    """Audio files right inside, or only disc folders (and picture folders) below, one of them with audio."""
    if _has_direct_audio(d):
        return True
    real = [e for e in _subdirs(d) if not system_folder(e.name) and e.name.casefold() not in PRESERVED]
    if not real or not all(DISC_RE.match(e.name) for e in real):
        return False
    for e in real:
        for _root, _dirs, files in os.walk(e.path):
            if any(os.path.splitext(f)[1].lower() in AUDIO for f in files):
                return True
    return False


def album_leaves(artist_dir: str) -> list[tuple[str, list[str]]]:
    """(album folder, the grouping folders above it) for every album under an artist's folder."""
    out = []
    stack: list[tuple[str, list[str]]] = [(artist_dir, [])]
    while stack:
        d, group = stack.pop()
        name = os.path.basename(d)
        if d != artist_dir and name.casefold() in PRESERVED:
            continue
        # Audio right in the artist's folder isn't an album; the albums below it still are. (The intake skips such
        # an artist altogether, but it never leaves files there.)
        if d != artist_dir and _is_album_leaf(d):
            out.append((d, group))
            continue
        for e in _subdirs(d):
            if system_folder(e.name):
                continue
            stack.append((e.path, group + [name] if d != artist_dir else group))
    return out


# ---------------------------------------------------------------- tags

def _first(tags, *keys) -> str:
    for k in keys:
        try:
            v = tags.get(k)
        except (KeyError, ValueError):
            v = None
        if v:
            v = v[0] if isinstance(v, list) else v
            v = str(v).strip()
            if v:
                return v
    return ""


def split_genres(values) -> list[str]:
    """Genre tags, split on ; | / and commas, trimmed, deduplicated case-insensitively (first spelling kept)."""
    out, seen = [], set()
    for raw in values or []:
        for part in re.split(r"[;|/,]", str(raw)):
            g = part.strip()
            if g and g.casefold() not in seen:
                seen.add(g.casefold())
                out.append(g)
    return out


def repair_cyrillic(s: str) -> str:
    """Cyrillic tags written in the old Windows code page (cp1251) and read as Latin-1 ("Ïðîùàé" -> "Прощай").
    Only text whose letters are mostly accented Latin, at least three of them: real accented names ("Hämatom",
    "L'Âme Immortelle", "Skálmöld") never are."""
    if not s or any(ord(c) > 0xFF for c in s):
        return s
    letters = [c for c in s if c.isalpha()]
    high = sum(1 for c in letters if 0xC0 <= ord(c) <= 0xFF)
    if high < 3 or high * 2 < len(letters):
        return s
    try:
        return s.encode("latin-1").decode("cp1251")
    except UnicodeError:
        return s


def _repaired(tg: dict) -> dict:
    out = dict(tg)
    for k in ("artist", "albumartist", "album", "title"):
        if isinstance(out.get(k), str):
            out[k] = repair_cyrillic(out[k])
    if isinstance(out.get("genres"), list):
        out["genres"] = [repair_cyrillic(g) for g in out["genres"]]
    return out


def read_tags(full: str) -> dict | None:
    """What the file's tags say, or None when they can't be read."""
    import mutagen

    try:
        f = mutagen.File(full, easy=True)
    except Exception:
        return None
    if f is None:
        return None
    t = f.tags or {}
    try:
        genres = t.get("genre") or []
    except (KeyError, ValueError):
        genres = []
    return {
        "artist": _first(t, "artist"),
        "albumartist": _first(t, "albumartist", "album artist", "album_artist"),
        "album": _first(t, "album"),
        "date": _first(t, "originaldate", "date", "year"),
        "title": _first(t, "title"),
        "track": _first(t, "tracknumber"),
        "disc": _first(t, "discnumber"),
        "genres": split_genres(genres),
        "type": _first(t, "releasetype", "musicbrainz_albumtype", "release type"),
        "compilation": _first(t, "compilation") in ("1", "true", "True"),
    }


def _num(s: str) -> str:
    m = re.match(r"\s*0*(\d+)", s or "")
    return m.group(1) if m else ""


_VARIOUS = {"various artists", "various", "va", "v.a.", "сборник"}


def kind_from_tags(tg: dict, folder: str) -> str:
    typ = (tg.get("type") or "").lower()
    for word, kind in (("live", "Live"), ("compilation", "Compilation"), ("demo", "Demo"), ("single", "Single"),
                       ("ep", "EP")):
        if re.search(rf"\b{word}\b", typ):
            return kind
    if tg.get("compilation"):
        return "Compilation"
    return classify_kind(folder)


# ---------------------------------------------------------------- the scan

def open_cache(db_path: str) -> sqlite3.Connection:
    Path(db_path).parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(db_path, timeout=60)
    db.execute("PRAGMA journal_mode=WAL")
    db.executescript(CACHE)
    return db


class _Tags:
    """Tag reads through the cache; the cache keeps only files seen in this scan."""

    def __init__(self, db: sqlite3.Connection):
        self.db = db
        self.old = {p: (s, m, t) for p, s, m, t in db.execute("SELECT path, size, mtime, tags FROM files")}
        self.new: dict[str, tuple[int, str, str]] = {}
        self.unreadable = 0

    def get(self, f: Found) -> dict:
        hit = self.old.get(f.path)
        if hit and hit[0] == f.size and hit[1] == f.mtime:
            tg = json.loads(hit[2])
        else:
            tg = read_tags(f.full)
            if tg is None:
                self.unreadable += 1
                tg = {"unreadable": True}
        self.new[f.path] = (f.size, f.mtime, json.dumps(tg, ensure_ascii=False))
        return _repaired(tg)  # the cache keeps what the file says; the repair applies to cached tags too

    def save(self) -> None:
        with self.db:
            self.db.execute("DELETE FROM files")
            self.db.executemany("INSERT INTO files(path, size, mtime, tags) VALUES (?,?,?,?)",
                                [(p, s, m, t) for p, (s, m, t) in self.new.items()])


def _row(f: Found, **kw) -> dict:
    return {"path": f.path, "size": f.size, "mtime": f.mtime, **kw}


def _scan_folders(root: str, tags: _Tags, fresh) -> Result:
    res = Result()
    for a in _subdirs(root):
        if a.name.casefold() in EXCLUDED_TOP or system_folder(a.name):
            continue
        for leaf, group in album_leaves(a.path):
            name = os.path.basename(leaf)
            year, album = parse_album_folder(name, a.name)
            kind = classify_kind(name, group[-1] if group else "")
            album_path = os.path.relpath(leaf, root).replace(os.sep, "/")
            folder = album_folder(album_path)
            for f in _audio_files(leaf, root):
                if not fresh(f):
                    res.recent += 1
                    continue
                no, title = parse_track_name(os.path.splitext(os.path.basename(f.path))[0])
                disc = disc_of(f.path[len(album_path) + 1:])
                tg = tags.get(f)
                res.rows.append(_row(
                    f, artist=a.name, album_path=album_path, album_folder=folder, album=album,
                    year=str(year) if year else "", kind=kind, disc=str(disc) if disc else "",
                    track_no=str(no) if no is not None else "", title=title, genres=";".join(tg.get("genres", []))))
    return res


def _scan_tags(root: str, tags: _Tags, fresh) -> Result:
    res = Result()
    for f in _audio_files(root, root):
        if not fresh(f):
            res.recent += 1
            continue
        parts = f.path.split("/")
        dirs = parts[:-1]
        disc_dir = None
        if dirs and DISC_RE.match(dirs[-1]) and len(dirs) > 1:
            disc_dir, dirs = dirs[-1], dirs[:-1]
        album_path = "/".join(dirs)
        folder_name = dirs[-1] if dirs else ""
        parent = dirs[-2] if len(dirs) > 1 else ""
        tg = tags.get(f)
        artist = tg.get("albumartist") or ""
        if not artist or artist.casefold() in _VARIOUS:
            artist = tg.get("artist") or artist
        artist = artist or parent or folder_name or "Unknown Artist"
        fyear, fname = parse_album_folder(folder_name, artist) if folder_name else (None, "")
        year = (re.match(r"\d{4}", tg.get("date") or "") or [None])[0] or (str(fyear) if fyear else "")
        no, ftitle = parse_track_name(os.path.splitext(parts[-1])[0])
        disc = _num(tg.get("disc", "")) or (str(disc_of(disc_dir)) if disc_dir and disc_of(disc_dir) else "")
        res.rows.append(_row(
            f, artist=artist, album_path=album_path, album_folder=album_path,
            album=tg.get("album") or fname or folder_name, year=year, kind=kind_from_tags(tg, folder_name),
            disc=disc, track_no=_num(tg.get("track", "")) or (str(no) if no is not None else ""),
            title=tg.get("title") or ftitle, genres=";".join(tg.get("genres", []))))
    return res


def scan(root: str, db_path: str, names: str = "tags", settle: float = SETTLE, now: float | None = None) -> Result:
    """Every audio file under root, described (see the module's doc). Raises when root is missing or empty."""
    if names not in NAMES:
        raise ValueError(f"names must be one of {', '.join(NAMES)}, not {names!r}")
    if not os.path.isdir(root) or not os.listdir(root):
        raise RuntimeError(f"the music folder {root} is missing or empty; is it mounted?")
    now = time.time() if now is None else now
    db = open_cache(db_path)
    tags = _Tags(db)

    def fresh(f: Found) -> bool:
        return now - f.mtime_s >= settle

    res = (_scan_folders if names == "folders" else _scan_tags)(root, tags, fresh)
    res.unreadable = tags.unreadable
    tags.save()
    db.close()
    return res


def main():
    here = Path(__file__).parent
    ap = argparse.ArgumentParser(description="Scan a music folder and summarize what the analyzer would see.")
    ap.add_argument("music_root")
    ap.add_argument("--names", choices=NAMES, default=os.environ.get("SCAN_NAMES", "tags"))
    ap.add_argument("--db", default=os.path.join(os.environ["DATA_DIR"], "features.sqlite") if os.environ.get("DATA_DIR") else str(here / "cache" / "features.sqlite"))
    args = ap.parse_args()
    t0 = time.time()
    res = scan(args.music_root, args.db, args.names, settle=0)
    rows = res.rows
    print(f"{len(rows)} tracks, {len({r['album_path'] for r in rows})} albums, {len({r['artist'] for r in rows})} "
          f"artists in {time.time() - t0:.0f}s; {res.unreadable} files with unreadable tags")
    print("kinds:", dict(Counter(r["kind"] for r in rows)))


if __name__ == "__main__":
    main()
