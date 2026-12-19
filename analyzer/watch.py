"""The analyzer service: it keeps the server's library in step with the music folder.

It scans the music folder (scan.py) when the server asks: at start, every SCAN_INTERVAL (a server setting), when a
script calls the server's webhook (POST /api/scan, say at the end of an import), or when an admin presses "Scan now".
It waits for those on GET /internal/scan. A scan that finds new or changed files analyzes them on the CPU
(analyze.run) and uploads the result (push.run); files still being copied are picked up a minute later, and a failed
run is retried every RETRY seconds.

Environment:
  SERVER_URL         http://pixel-radio:8080        MUSIC_ROOT        /music
  DATA_DIR           /data (features.sqlite and the models)
  WORKER_TOKEN       the server's worker token; without it, the file the server writes (WORKER_TOKEN_FILE,
                     default /worker/token: mount the server's token folder there, read-only)
  SCAN_NAMES         tags (default) or folders: where artist, album and title come from (see scan.py)
  ANALYZER_WORKERS   1 (files analyzed at once)       ANALYZER_THREADS  threads per file (ONNX), default 2
  MUSICBRAINZ_CONTACT  your email or URL, sent to MusicBrainz with every lookup (see graph.py)

It also refreshes the artist graph and the artist pages' biographies (graph.py, daily). Everything it does and every
failure goes to its log (docker logs). What the server's users need to know it also reports to the server
(POST /internal/activity), which anyone signed in can read (GET /api/activity):
  - analysis_started: a scan found tracks to analyze (once per batch, not again on its retries),
  - analysis_done: what was added, updated (renamed/retagged) and removed,
  - analysis_failed once per failure streak (it keeps retrying quietly), then analysis_recovered,
  - graph_failed / graph_recovered, the same for the artist graph and biographies,
  - unresolved_artists: new artists it couldn't confirm on MusicBrainz.
"""

from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import Counter
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))

DATA_DIR = os.environ.get("DATA_DIR", "/data")
os.environ.setdefault("MODELS_DIR", os.path.join(DATA_DIR, "models"))

import analyze  # noqa: E402
import graph  # noqa: E402
import push  # noqa: E402
import scan  # noqa: E402

MUSIC_ROOT = os.environ.get("MUSIC_ROOT", "/music")
DB = os.path.join(DATA_DIR, "features.sqlite")
SERVER = os.environ.get("SERVER_URL", "http://pixel-radio:8080").rstrip("/")
NAMES = os.environ.get("SCAN_NAMES", "tags").strip().lower()
WORKERS = int(os.environ.get("ANALYZER_WORKERS", "1"))
RETRY = 300  # seconds before a failed run is tried again
GRAPH_EVERY = 24 * 3600
MAX_ALBUMS = 15  # albums listed in analysis_started
TOKEN = ""


def log(msg: str) -> None:
    print(time.strftime("%Y-%m-%dT%H:%M:%SZ ", time.gmtime()) + msg, flush=True)


def report(kind: str, **data) -> bool:
    """Tell the server (POST /internal/activity). Never raises: True when the server has it."""
    try:
        push.post(SERVER, TOKEN, "/internal/activity", json.dumps({"kind": kind, "data": data}).encode())
        return True
    except Exception as e:
        log(f"couldn't report {kind} to the server: {type(e).__name__}: {e}")
        return False


def albums(rows: list[dict]) -> tuple[list[dict], int]:
    """The albums among the rows, biggest first, capped; and how many more there are."""
    c = Counter((r["artist"], r["album"] or r["album_path"]) for r in rows)
    top = [{"artist": a, "album": b, "tracks": n} for (a, b), n in c.most_common(MAX_ALBUMS)]
    return top, max(0, len(c) - MAX_ALBUMS)


def get_state(key: str) -> str | None:
    db = analyze.open_db(DB)
    db.execute("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)")
    row = db.execute("SELECT value FROM meta WHERE key = ?", (key,)).fetchone()
    db.close()
    return row[0] if row else None


def set_state(key: str, value: str | None) -> None:
    db = sqlite3.connect(DB, timeout=60)
    db.execute("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)")
    if value is None:
        db.execute("DELETE FROM meta WHERE key = ?", (key,))
    else:
        db.execute("INSERT OR REPLACE INTO meta(key, value) VALUES (?, ?)", (key, value))
    db.commit()
    db.close()


def run_scan() -> bool:
    """One scan, analysis and upload. True when files were left for later (still being copied)."""
    t0 = time.time()
    found = scan.scan(MUSIC_ROOT, DB, NAMES)
    rows = found.rows
    todo = analyze.pending(rows, DB)
    log(f"scan: {len(rows)} tracks in {time.time() - t0:.0f}s, {len(todo)} new or changed"
        + (f", {found.recent} still being copied" if found.recent else "")
        + (f", {found.unreadable} with unreadable tags" if found.unreadable else ""))
    # once per batch: a run that fails and is retried (or a restart) doesn't announce it again
    batch = hashlib.sha1("\n".join(sorted(r["path"] for r in todo)).encode()).hexdigest()
    if todo and get_state("announced_batch") != batch:
        set_state("announced_batch", batch)
        top, more = albums(todo)
        report("analysis_started", tracks=len(todo), albums=top, more_albums=more)
    a = analyze.run(rows, DB, MUSIC_ROOT, workers=WORKERS)
    p = push.run(SERVER, TOKEN, DB, present_paths={r["path"] for r in rows})
    took = time.time() - t0
    if todo or p["uploaded"] or p["gone"]:
        log(f"done in {took:.0f}s: analyzed {a['analyzed']}, reused {a['reused']}, errors {a['errors']}; "
            f"uploaded {p['uploaded']}, server has {p['present']} tracks, {p['gone']} gone")
    if a["errors"]:
        log(f"{a['errors']} files couldn't be analyzed; see the lines above")
    if todo or p["gone"]:
        report("analysis_done", added=a["analyzed"], updated=a["reused"], removed=p["gone"], errors=a["errors"],
               seconds=round(took), library=p["present"])
    return found.recent > 0


def wait_for_request(seq: int, epoch: str, timeout: float) -> tuple[int, str, bool]:
    """Wait (at most timeout seconds, a minute per call) for the server to ask for a scan.
    Returns the server's (seq, epoch) and whether a scan is asked for."""
    q = urllib.parse.urlencode({"after": seq, "epoch": epoch})
    req = urllib.request.Request(f"{SERVER}/internal/scan?{q}", headers={"Authorization": f"Bearer {TOKEN}"})
    with urllib.request.urlopen(req, timeout=max(5.0, min(timeout, 60.0)) + 10) as r:
        doc = json.loads(r.read())
    new_seq, new_epoch = int(doc["seq"]), str(doc["epoch"])
    if new_epoch != epoch:  # a restarted server: anything it counted since was asked of us
        return new_seq, new_epoch, bool(epoch) and new_seq > 0
    return new_seq, new_epoch, new_seq > seq


def graph_tick() -> bool:
    """Artist graph: daily, and right away when the library has an artist the graph hasn't seen. True when it ran."""
    db = graph.open_db(DB)
    artists = graph.library_artists(db)
    names = hashlib.sha1("\n".join(sorted(artists)).encode()).hexdigest()
    last = float(get_state("graph_built_at") or 0)
    if not artists or (time.time() - last < GRAPH_EVERY and get_state("graph_artists") == names
                       and get_state("info_hash")):
        db.close()
        return False
    t0 = time.time()
    stats = graph.refresh(db, artists)
    info_stats = graph.refresh_info(db, artists)
    doc = graph.graph_doc(db, artists)
    info = graph.info_doc(db, artists)
    db.close()
    h = hashlib.sha1(json.dumps(doc["edges"], sort_keys=True).encode()).hexdigest()
    if h != get_state("graph_hash"):
        res = graph.push_graph(SERVER, TOKEN, doc)
        set_state("graph_hash", h)
        log(f"graph pushed: {res}")
    # artist pages: biographies and tags
    hi = hashlib.sha1(json.dumps(info, sort_keys=True).encode()).hexdigest()
    if info["artists"] and hi != get_state("info_hash"):
        res = graph.push_info(SERVER, TOKEN, info)
        set_state("info_hash", hi)
        log(f"artist info pushed: {res}")
    set_state("graph_built_at", str(time.time()))
    set_state("graph_artists", names)
    log(f"graph refreshed in {time.time() - t0:.0f}s: {stats}; artist info {info_stats}")
    if stats.get("new_unresolved"):
        log("couldn't confirm these new artists on MusicBrainz (no wild-card links or biography until they are; "
            "a typo in the folder name is the usual cause): " + ", ".join(stats["new_unresolved"]))
        report("unresolved_artists", names=stats["new_unresolved"])
    # A source that refuses every lookup (an API that went behind a paywall, a blocked address): raise, so main()
    # reports one failure for the streak. What did work was pushed above.
    broken = [what for what, st, ok in (
        ("MusicBrainz/ListenBrainz", stats, stats["resolved"] + stats["unresolved"] + stats["fetched"]),
        ("biographies (MusicBrainz/Wikipedia)", info_stats, info_stats["fetched"]),
    ) if st["errors"] >= 3 and ok == 0]
    if broken:
        last = info_stats.get("last_error") or stats.get("last_error")
        raise RuntimeError(f"every lookup failed for {' and '.join(broken)}; last: {last}")
    return True


def graph_run() -> None:
    """graph_tick, with its own failure streak: the artist graph is optional, its failures never block analysis."""
    try:
        if graph_tick() and get_state("graph_failing") and report("graph_recovered"):
            set_state("graph_failing", None)  # a skipped run proves nothing
    except Exception as e:
        err = f"{type(e).__name__}: {e}"
        log(f"graph refresh failed, retrying later: {err}")
        try:
            if not get_state("graph_failing") and report("graph_failed", error=err[:300]):
                set_state("graph_failing", "1")
        except sqlite3.Error as e2:
            log(f"couldn't record the failure: {e2}")


def main() -> None:
    global TOKEN
    if NAMES not in scan.NAMES:
        sys.exit(f"SCAN_NAMES must be one of {', '.join(scan.NAMES)}, not {NAMES!r}")
    while not (TOKEN := push.find_token()):  # the server writes its token file at its first start
        log("waiting for the server's worker token (WORKER_TOKEN, or WORKER_TOKEN_FILE from the server's token folder)")
        time.sleep(10)
    import effnet

    effnet.ensure_models()
    log(f"music {MUSIC_ROOT} (names from {NAMES}), data {DATA_DIR}, server {SERVER}, {WORKERS} worker(s)")
    seq, epoch = -1, ""
    due = time.time()  # scan at start
    while True:
        if time.time() >= due:
            due = float("inf")
            # A failure streak is reported once, and its end once; a report the server didn't take is tried again
            # on the next run (the state changes only once the server has it).
            try:
                if run_scan():
                    due = time.time() + scan.SETTLE
                if get_state("failing") and report("analysis_recovered"):
                    set_state("failing", None)
            except Exception as e:  # keep the service alive; retry later
                err = f"{type(e).__name__}: {e}" if not isinstance(e, push.PushError) else str(e)
                log(f"run failed, retrying in {RETRY // 60} minutes: {err}")
                due = time.time() + RETRY
                try:
                    if not get_state("failing") and report("analysis_failed", error=err[:500],
                                                            retry_minutes=RETRY // 60):
                        set_state("failing", time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()))
                except sqlite3.Error as e2:  # never let the bookkeeping take the service down (and restart it)
                    log(f"couldn't record the failure: {e2}")
            graph_run()
        try:
            seq, epoch, asked = wait_for_request(seq, epoch, due - time.time())
            if asked:
                due = time.time()
            elif due == float("inf") and time.time() - float(get_state("graph_built_at") or 0) >= GRAPH_EVERY:
                graph_run()  # daily, even when nothing asks for scans
        except (urllib.error.URLError, OSError, ValueError, KeyError) as e:
            if isinstance(e, urllib.error.HTTPError) and e.code in (401, 403):
                log(f"the server refused the worker token ({e.code}): check WORKER_TOKEN")
            else:
                log(f"server not reachable ({type(e).__name__}: {e}); trying again")
            time.sleep(min(30.0, max(1.0, due - time.time())))


if __name__ == "__main__":
    main()
