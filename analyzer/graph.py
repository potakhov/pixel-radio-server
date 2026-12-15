"""Artist graph: who is like whom, according to listeners rather than audio.

For every library artist:
  1. MusicBrainz ID, resolved by name and *confirmed by albums*: among the name matches, the candidate with the most
     release groups matching our album folders wins. Unconfirmed artists are reported, never guessed.
  2. Similar artists from ListenBrainz (labs similar-artists, by MBID, no key), normalized to 0..1. Last.fm's
     artist.getSimilar was the second source until Last.fm put its API behind a Pro subscription (December 2026);
     the lists it gave are kept as they were and no longer refreshed.
The graph (edges to library artists and to artists we don't have, for the suggested artists on the Account page) is pushed to the
radio server's /internal/graph. Results are cached in the analyzer DB: MBIDs once, similar lists for 30 days.

It also gathers what the artist pages show: the English Wikipedia article's introduction that
MusicBrainz links to (through Wikidata) and the artist's MusicBrainz genres, pushed to /internal/artists.

    uv run python graph.py [--db cache/features.sqlite] [--server URL] [--report]

The library is what the last scan found (scan.py). MusicBrainz asks every client to say who runs it: set
MUSICBRAINZ_CONTACT to an email address or URL of yours, and it goes into the User-Agent of these requests.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sqlite3
import sys
import time
import unicodedata
import urllib.error
import urllib.parse
import urllib.request
from collections import defaultdict
from pathlib import Path

HERE = Path(__file__).parent
UA = "pixel-radio/0.2 ( {} )".format(
    os.environ.get("MUSICBRAINZ_CONTACT", "").strip() or "https://github.com/potakhov/pixel-radio-server")
LB_ALGO = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"
SIMILAR_MAX_AGE = 30 * 86400
INFO_MAX_AGE = 30 * 86400
UNRESOLVED_RETRY = 7 * 86400

SCHEMA = """
CREATE TABLE IF NOT EXISTS artist_mbid (
  name        TEXT PRIMARY KEY,   -- library artist name (folder)
  mbid        TEXT,               -- NULL when unresolved
  mb_name     TEXT,
  confidence  TEXT NOT NULL,      -- albums (confirmed by >=1 album) | manual | unresolved
  matched     INTEGER NOT NULL DEFAULT 0,
  checked_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS similar (
  source      TEXT NOT NULL,      -- listenbrainz | lastfm (no longer fetched; kept as of 2026-12-05)
  from_name   TEXT NOT NULL,      -- library artist
  to_name     TEXT NOT NULL,
  to_mbid     TEXT,
  score       REAL NOT NULL,      -- normalized 0..1 within (source, from_name)
  fetched_at  INTEGER NOT NULL,
  PRIMARY KEY (source, from_name, to_name)
);
CREATE TABLE IF NOT EXISTS similar_fetch (
  source TEXT NOT NULL, from_name TEXT NOT NULL, fetched_at INTEGER NOT NULL, ok INTEGER NOT NULL,
  PRIMARY KEY (source, from_name)
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS artist_info (
  name        TEXT PRIMARY KEY,   -- library artist
  bio         TEXT NOT NULL,      -- biography, plain text, paragraphs split by blank lines ('' when none)
  tags        TEXT NOT NULL,      -- JSON list, strongest first: MusicBrainz genres (Last.fm tags before 2026-12)
  url         TEXT NOT NULL,      -- the page the bio comes from (credited under it)
  listeners   INTEGER NOT NULL DEFAULT 0,  -- Last.fm listeners; no longer fetched
  fetched_at  INTEGER NOT NULL,
  source      TEXT NOT NULL DEFAULT ''     -- where the bio comes from: wikipedia | last.fm ('' when none)
);
"""


def log(msg: str) -> None:
    print(time.strftime("%Y-%m-%dT%H:%M:%SZ ", time.gmtime()) + msg, flush=True)


# ---------------------------------------------------------------- HTTP with per-host pacing

_last: dict[str, float] = {}


def _backoff(attempt: int, retry_after: str | None = None) -> float:
    """Seconds to wait before the next attempt: what the server asked for (Retry-After, capped at a minute), else
    5, 10, 20, 40 s. MusicBrainz answers 503 when it's busy or we're too fast, and asks for a pause."""
    try:
        return min(60.0, max(1.0, float(retry_after)))
    except (TypeError, ValueError):
        return 5.0 * 2 ** attempt


def get_json(url: str, min_gap: float = 1.1, retries: int = 5):
    host = urllib.parse.urlparse(url).netloc
    for attempt in range(retries):
        wait = _last.get(host, 0) + min_gap - time.time()
        if wait > 0:
            time.sleep(wait)
        _last[host] = time.time()
        req = urllib.request.Request(url, headers={"User-Agent": UA, "Accept": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                return json.loads(r.read().decode("utf-8"))
        except json.JSONDecodeError:  # an empty or HTML body under load: retry
            if attempt < retries - 1:
                time.sleep(3 * (attempt + 1))
                continue
            raise
        except urllib.error.HTTPError as e:
            if e.code in (429, 502, 503, 504) and attempt < retries - 1:
                time.sleep(_backoff(attempt, e.headers.get("Retry-After") if e.headers else None))
                continue
            if e.code == 404:
                return None
            raise
        except (urllib.error.URLError, TimeoutError):
            if attempt < retries - 1:
                time.sleep(_backoff(attempt))
                continue
            raise
    return None


# ---------------------------------------------------------------- names

_BRACKETS = re.compile(r"\s*[\(\[][^)\]]*[\)\]]\s*")


def norm(s: str) -> str:
    """Comparison key: case, accents, punctuation and a leading 'the' don't matter."""
    s = unicodedata.normalize("NFKD", s or "")
    s = "".join(c for c in s if not unicodedata.combining(c)).casefold()
    s = re.sub(r"[^\w]+", " ", s).strip()
    return s[4:] if s.startswith("the ") else s


def album_key(s: str) -> str:
    return norm(_BRACKETS.sub(" ", s or ""))


# ---------------------------------------------------------------- MusicBrainz resolution

def resolve(name: str, albums: set[str]) -> tuple[str | None, str | None, str, int]:
    """(mbid, mb_name, confidence, matched_albums)."""
    q = urllib.parse.quote(f'artist:"{name}"')
    res = get_json(f"https://musicbrainz.org/ws/2/artist/?query={q}&limit=8&fmt=json") or {}
    cands = [a for a in res.get("artists", []) if int(a.get("score", 0)) >= 80 and
             (norm(a["name"]) == norm(name) or any(norm(x.get("name", "")) == norm(name) for x in a.get("aliases", [])))]
    best, best_n = None, 0
    for a in cands[:4]:
        rg = get_json(f"https://musicbrainz.org/ws/2/release-group?artist={a['id']}&limit=100&fmt=json") or {}
        titles = {album_key(g.get("title", "")) for g in rg.get("release-groups", [])}
        n = len(titles & albums)
        if n > best_n:
            best, best_n = a, n
    if best:
        return best["id"], best["name"], "albums", best_n
    return None, None, "unresolved", 0


# ---------------------------------------------------------------- similar-artist sources

def lb_similar(mbid: str) -> list[tuple[str, str | None, float]]:
    url = f"https://labs.api.listenbrainz.org/similar-artists/json?artist_mbids={mbid}&algorithm={LB_ALGO}"
    data = get_json(url) or []
    rows = [(d["name"], d.get("artist_mbid"), float(d.get("score") or 0)) for d in data if d.get("name")]
    top = max((s for _, _, s in rows), default=0) or 1
    return [(n, m, s / top) for n, m, s in rows]


# ---------------------------------------------------------------- artist pages: biography and genres

def mb_artist(mbid: str) -> dict:
    return get_json(f"https://musicbrainz.org/ws/2/artist/{mbid}?inc=url-rels+genres&fmt=json") or {}


def wikidata_id(mb: dict) -> str | None:
    for r in mb.get("relations") or []:
        if r.get("type") == "wikidata":
            return ((r.get("url") or {}).get("resource") or "").rstrip("/").rsplit("/", 1)[-1] or None
    return None


def enwiki_link(mb: dict) -> str | None:
    """An older MusicBrainz entry's direct link to an English Wikipedia article, as a title."""
    for r in mb.get("relations") or []:
        u = urllib.parse.urlparse((r.get("url") or {}).get("resource") or "")
        if r.get("type") == "wikipedia" and u.netloc == "en.wikipedia.org" and u.path.startswith("/wiki/"):
            return urllib.parse.unquote(u.path[len("/wiki/"):]).replace("_", " ")
    return None


def enwiki_title(mb: dict) -> str | None:
    """The English Wikipedia article MusicBrainz links to: through Wikidata (most artists), else directly."""
    q = wikidata_id(mb)
    if q:
        data = get_json(f"https://www.wikidata.org/wiki/Special:EntityData/{q}.json", min_gap=0.2) or {}
        ents = data.get("entities") or {}
        ent = ents.get(q) or next(iter(ents.values()), {})  # a merged item answers under its new id
        title = ((ent.get("sitelinks") or {}).get("enwiki") or {}).get("title")
        if title:
            return title
    return enwiki_link(mb)


def clean_extract(text: str) -> str:
    """Wikipedia's plain-text introduction, one paragraph per line, as paragraphs split by blank lines."""
    paras = [re.sub(r"[ \t]+", " ", p).strip() for p in (text or "").replace("\r", "").split("\n")]
    return "\n\n".join(p for p in paras if p)


def wiki_intro(title: str) -> tuple[str, str]:
    """(introduction, article URL); ('', '') when the article doesn't exist."""
    params = {"action": "query", "prop": "extracts|info", "exintro": "1", "explaintext": "1", "redirects": "1",
              "inprop": "url", "titles": title, "format": "json", "formatversion": "2"}
    data = get_json("https://en.wikipedia.org/w/api.php?" + urllib.parse.urlencode(params), min_gap=0.2) or {}
    pages = (data.get("query") or {}).get("pages") or []
    page = pages[0] if pages else {}
    bio = clean_extract(page.get("extract", "")) if not page.get("missing") else ""
    return (bio, page.get("fullurl") or "") if bio else ("", "")


def mb_genres(mb: dict) -> list[str]:
    gs = sorted((g for g in mb.get("genres") or [] if g.get("name")), key=lambda g: -g.get("count", 0))
    return [g["name"] for g in gs[:6]]


def merge_info(old: tuple | None, bio: str, url: str, genres: list[str]) -> tuple[str, list[str], str, str]:
    """(bio, tags, url, source) to store. What the sources don't have keeps what we had, so the Last.fm biographies
    fetched before December 2026 stay for artists without a Wikipedia article."""
    old_bio, old_tags, old_url, old_source = old or ("", "[]", "", "")
    tags = genres or json.loads(old_tags)
    if bio:
        return bio, tags, url, "wikipedia"
    if old_bio:
        return old_bio, tags, old_url, old_source
    return "", tags, "", ""


def refresh_info(db: sqlite3.Connection, artists: dict[str, set[str]]) -> dict:
    """Biographies and genres older than INFO_MAX_AGE (a new artist's at once), for artists with a confirmed MBID."""
    now = int(time.time())
    have = {r[0]: r[1:] for r in db.execute("SELECT name, bio, tags, url, source, fetched_at FROM artist_info")}
    mbids = {n: m for n, m in db.execute("SELECT name, mbid FROM artist_mbid WHERE mbid IS NOT NULL")}
    stats = {"fetched": 0, "errors": 0}
    for name in sorted(artists):
        old = have.get(name)
        if (old and now - old[4] < INFO_MAX_AGE) or not mbids.get(name):
            continue
        try:
            mb = mb_artist(mbids[name])
            title = enwiki_title(mb)
            bio, url = wiki_intro(title) if title else ("", "")
        except Exception as e:
            log(f"artist info {name}: {type(e).__name__}: {e}")
            stats["errors"] += 1
            stats["last_error"] = f"{name}: {type(e).__name__}: {e}"
            continue
        bio, tags, url, source = merge_info(old[:4] if old else None, bio, url, mb_genres(mb))
        db.execute("INSERT OR REPLACE INTO artist_info(name, bio, tags, url, source, fetched_at) VALUES (?,?,?,?,?,?)",
                   (name, bio, json.dumps(tags), url, source, now))
        db.commit()
        stats["fetched"] += 1
    return stats


def info_doc(db: sqlite3.Connection, artists: dict[str, set[str]]) -> dict:
    """What the artist pages show, per library artist, for the server's /internal/artists."""
    out = {}
    for name, bio, tags, url, source in db.execute("SELECT name, bio, tags, url, source FROM artist_info"):
        if name in artists:
            out[name] = {"bio": bio, "tags": json.loads(tags), "url": url, "source": source}
    return {"version": 1, "source": "wikipedia", "artists": out}


def push_info(server: str, token: str, doc: dict) -> dict:
    import push

    return json.loads(push.post(server, token, "/internal/artists", json.dumps(doc).encode()))


# ---------------------------------------------------------------- build

def library_artists(db: sqlite3.Connection) -> dict[str, set[str]]:
    """artist -> normalized album titles, for the tracks the last scan found."""
    out: dict[str, set[str]] = defaultdict(set)
    have = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type = 'table'")}
    if not {"tracks", "files"} <= have:
        return out
    for artist, album in db.execute(
            "SELECT DISTINCT t.artist, t.album FROM tracks t JOIN files f ON f.path = t.path WHERE t.artist != ''"):
        out[artist].add(album_key(album or ""))
    return out


def open_db(path: str) -> sqlite3.Connection:
    db = sqlite3.connect(path)
    db.executescript(SCHEMA)
    if "source" not in {r[1] for r in db.execute("PRAGMA table_info(artist_info)")}:
        # every biography before this column came from Last.fm
        db.execute("ALTER TABLE artist_info ADD COLUMN source TEXT NOT NULL DEFAULT ''")
        db.execute("UPDATE artist_info SET source = 'last.fm' WHERE bio != ''")
        db.commit()
    return db


def refresh(db: sqlite3.Connection, artists: dict[str, set[str]]) -> dict:
    now = int(time.time())
    stats = {"resolved": 0, "unresolved": 0, "fetched": 0, "errors": 0}
    known = {n: (m, c, t) for n, m, c, t in db.execute("SELECT name, mbid, confidence, checked_at FROM artist_mbid")}
    for name in sorted(artists):
        k = known.get(name)
        if k and (k[1] in ("albums", "manual") or now - k[2] < UNRESOLVED_RETRY):
            continue
        try:
            mbid, mb_name, conf, n = resolve(name, artists[name])
        except Exception as e:
            log(f"musicbrainz {name}: {type(e).__name__}: {e}")
            stats["errors"] += 1
            stats["last_error"] = f"MusicBrainz {name}: {type(e).__name__}: {e}"
            continue
        db.execute("INSERT OR REPLACE INTO artist_mbid VALUES (?,?,?,?,?,?)", (name, mbid, mb_name, conf, n, now))
        db.commit()
        stats["resolved" if mbid else "unresolved"] += 1
        if not mbid and not k:  # first attempt for this artist (a new intake), not a weekly retry
            stats.setdefault("new_unresolved", []).append(name)
        log(f"musicbrainz {name}: {conf}" + (f" ({mb_name}, {n} albums)" if mbid else ""))

    mbids = {n: m for n, m in db.execute("SELECT name, mbid FROM artist_mbid")}
    fetched = {(s, n): t for s, n, t in db.execute("SELECT source, from_name, fetched_at FROM similar_fetch WHERE ok = 1")}
    sources = [("listenbrainz", lambda n: lb_similar(mbids[n]) if mbids.get(n) else None)]
    for source, fetch in sources:
        for name in sorted(artists):
            if now - fetched.get((source, name), 0) < SIMILAR_MAX_AGE:
                continue
            try:
                rows = fetch(name)
            except Exception as e:
                log(f"{source} {name}: {type(e).__name__}: {e}")
                stats["errors"] += 1
                stats["last_error"] = f"{source} {name}: {type(e).__name__}: {e}"
                continue
            if rows is None:  # no MBID for ListenBrainz
                continue
            db.execute("DELETE FROM similar WHERE source = ? AND from_name = ?", (source, name))
            db.executemany("INSERT OR REPLACE INTO similar VALUES (?,?,?,?,?,?)",
                           [(source, name, to, mb, round(sc, 4), now) for to, mb, sc in rows if norm(to) != norm(name)])
            db.execute("INSERT OR REPLACE INTO similar_fetch VALUES (?,?,?,1)", (source, name, now))
            db.commit()
            stats["fetched"] += 1
    return stats


def graph_doc(db: sqlite3.Connection, artists: dict[str, set[str]]) -> dict:
    """Edges keyed by library artist. 'to' is a library artist name when we have them, else the outside name."""
    lib_by_norm = {norm(a): a for a in artists}
    lib_by_mbid = {m: n for n, m in db.execute("SELECT name, mbid FROM artist_mbid WHERE mbid IS NOT NULL") if n in artists}
    merged: dict[tuple[str, str], dict] = {}
    for source, frm, to, to_mbid, score in db.execute("SELECT source, from_name, to_name, to_mbid, score FROM similar"):
        if frm not in artists:
            continue
        lib = lib_by_mbid.get(to_mbid) if to_mbid else None
        lib = lib or lib_by_norm.get(norm(to))
        key = (frm, lib or norm(to))
        e = merged.setdefault(key, {"from": frm, "to": lib or to, "in_library": bool(lib), "mbid": to_mbid, "sources": {}})
        e["sources"][source] = max(score, e["sources"].get(source, 0))
        if to_mbid and not e["mbid"]:
            e["mbid"] = to_mbid
    edges = []
    for e in merged.values():
        if e["in_library"] and e["to"] == e["from"]:
            continue
        s = e["sources"]
        # both sources agreeing is stronger evidence than either alone
        e["w"] = round(max(s.values()) if len(s) == 1 else min(1.0, (sum(s.values()) / len(s)) * 1.15), 4)
        edges.append(e)
    edges.sort(key=lambda e: (e["from"], -e["w"]))
    mb = {n: m for n, m in db.execute("SELECT name, mbid FROM artist_mbid WHERE mbid IS NOT NULL") if n in artists}
    return {"version": 1, "built_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "mbids": mb, "edges": edges}


def push_graph(server: str, token: str, doc: dict) -> dict:
    import push

    return json.loads(push.post(server, token, "/internal/graph", json.dumps(doc).encode()))


def report(db: sqlite3.Connection, artists: dict[str, set[str]]) -> None:
    rows = list(db.execute("SELECT name, confidence, mb_name, matched FROM artist_mbid ORDER BY confidence, name"))
    unresolved = [r[0] for r in rows if r[1] == "unresolved"]
    print(f"artists: {len(artists)}; resolved {sum(r[1] != 'unresolved' for r in rows)}, unresolved {len(unresolved)}")
    if unresolved:
        print("  unresolved:", ", ".join(unresolved))
    doc = graph_doc(db, artists)
    inlib = [e for e in doc["edges"] if e["in_library"]]
    out = [e for e in doc["edges"] if not e["in_library"]]
    linked = {e["from"] for e in inlib} | {e["to"] for e in inlib}
    print(f"edges: {len(inlib)} within the library ({len(linked)} artists linked), {len(out)} to artists we don't have")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default=os.path.join(os.environ["DATA_DIR"], "features.sqlite") if os.environ.get("DATA_DIR") else str(HERE / "cache" / "features.sqlite"))
    ap.add_argument("--server", default=os.environ.get("SERVER_URL"))
    ap.add_argument("--report", action="store_true", help="print coverage and exit (no network)")
    args = ap.parse_args()
    db = open_db(args.db)
    artists = library_artists(db)
    if not args.report:
        log(f"refresh: {refresh(db, artists)}")
        log(f"artist info: {refresh_info(db, artists)}")
    report(db, artists)
    if args.server and not args.report:
        sys.path.insert(0, str(HERE))
        import push

        print(push_graph(args.server, push.token_from_env(), graph_doc(db, artists)))
        print(push_info(args.server, push.token_from_env(), info_doc(db, artists)))


if __name__ == "__main__":
    main()
