"""Upload analyzed tracks to the radio server, incrementally.

    SERVER_URL=http://localhost:8080 uv run python push.py [--db cache/features.sqlite]
    (token: WORKER_TOKEN, or the server's worker-token file named by WORKER_TOKEN_FILE, or analyzer/.worker-token)

1. Only tracks found by the last scan (scan.py) with good features count as present; others become "gone" on the
   server (never deleted there, so history keeps resolving).
2. Only rows that changed since the last successful push are uploaded (tracked in the `pushed` table).
3. The PCA projection (raw 1280-d EffNet -> 128-d) is refitted and uploaded whenever anything changed.
   The server re-projects every track at load, so a refit is consistent by construction.
4. Commit: the server marks exactly the present track IDs and reloads its library.

Safety: if the present set shrinks by more than 5% since the last push (a missing or half-mounted music folder),
nothing is sent unless --force.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import sqlite3
import sys
import urllib.error
import urllib.request
from pathlib import Path

import numpy as np

HERE = Path(__file__).parent
DIM = 128
BATCH = 500
SHRINK_LIMIT = 0.05

STATE = """
CREATE TABLE IF NOT EXISTS pushed (track_id TEXT PRIMARY KEY, sig TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
"""


class PushError(RuntimeError):
    pass


def _norm(x: np.ndarray) -> np.ndarray:
    return x / np.maximum(np.linalg.norm(x, axis=-1, keepdims=True), 1e-9)


def projection(raw: np.ndarray, classes: list[str], dim: int = DIM) -> dict:
    """y = normalize(normalize(x - mean) @ W): the same centring station.py applies, then PCA."""
    # PCA from the covariance matrix (1280 x 1280, accumulated a block of tracks at a time) rather than an SVD of
    # the whole [tracks, 1280] matrix: the SVD needed ~1.1 GB at 16k tracks and outgrew the analyzer's memory
    # limit (2026-11-08). Same components up to sign; the server re-projects every track at load, and cosines
    # between projected tracks don't depend on the signs.
    n, d = raw.shape
    mean = raw.mean(axis=0, dtype=np.float64)
    s1, s2 = np.zeros(d), np.zeros((d, d))
    for i in range(0, n, 4096):
        x = _norm(raw[i:i + 4096].astype(np.float64) - mean)
        s1 += x.sum(axis=0)
        s2 += x.T @ x
    mu = s1 / n
    vals, vecs = np.linalg.eigh(s2 - n * np.outer(mu, mu))
    vals, vecs = np.clip(vals[::-1], 0, None), vecs[:, ::-1]
    w = vecs[:, :dim]
    w = w * np.sign(w[np.abs(w).argmax(axis=0), np.arange(dim)])  # a fixed sign: largest loading positive
    w = w.astype(np.float32)  # [1280, dim]
    explained = float(vals[:dim].sum() / vals.sum())
    print(f"projection: {raw.shape[1]} -> {dim}, explained variance {explained:.3f}", flush=True)
    return {
        "version": 1, "dim_in": raw.shape[1], "dim_out": dim,
        "mean": base64.b64encode(mean.astype("<f4").tobytes()).decode(),
        "w": base64.b64encode(np.ascontiguousarray(w).astype("<f4").tobytes()).decode(),
        "classes": classes,
    }


def post(server: str, token: str, path: str, body: bytes) -> bytes:
    req = urllib.request.Request(server.rstrip("/") + path, data=body, method="POST",
                                 headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=300) as r:
            return r.read()
    except urllib.error.HTTPError as e:
        raise PushError(f"{path}: HTTP {e.code}: {e.read().decode('utf-8', 'replace')}") from None
    except urllib.error.URLError as e:
        raise PushError(f"{path}: {e.reason}") from None


def wire(r: dict) -> dict:
    return {
        "track_id": r["track_id"], "path": r["path"], "artist": r["artist"], "album_path": r["album_path"] or "",
        "album_folder": r.get("album_folder") or r["album_path"] or "", "size": r["size"] or 0, "mtime": r["mtime"] or "",
        "album": r["album"] or "", "year": r["year"] or "", "kind": r["kind"] or "", "disc": r["disc"] or "",
        "track_no": r["track_no"] or "", "title": r["title"] or "", "genres": r["genres"] or "",
        "duration": r["duration"] or 0, "lufs": r["lufs"], "peak": r["peak"],
        "embedding": base64.b64encode(r["embedding"]).decode(), "styles": base64.b64encode(r["styles"]).decode(),
        "analyzer_version": r["analyzer_version"],
    }


def signature(w: dict) -> str:
    """Changes when anything the server stores for the track changes (metadata, path or features)."""
    h = hashlib.sha1(json.dumps({k: v for k, v in w.items() if k not in ("embedding", "styles")}, sort_keys=True).encode())
    h.update(w["embedding"].encode())
    h.update(w["styles"].encode())
    return h.hexdigest()


def scanned_paths(db: sqlite3.Connection) -> set[str]:
    """The files the last scan found."""
    return {p for (p,) in db.execute("SELECT path FROM files")}


def run(server: str, token: str, db_path: str, force: bool = False, full: bool = False,
        present_paths: set[str] | None = None) -> dict:
    """present_paths: the files scanned just now (default: the last scan's, from the database)."""
    import analyze
    import scan

    analyze.open_db(db_path).close()  # the schema, as the analysis left it
    scan.open_cache(db_path).close()
    db = sqlite3.connect(db_path)
    db.row_factory = sqlite3.Row
    db.executescript(STATE)
    in_scan = present_paths if present_paths is not None else scanned_paths(db)
    rows = [dict(r) for r in db.execute(
        "SELECT * FROM tracks WHERE error IS NULL AND embedding IS NOT NULL ORDER BY path")]
    rows = [r for r in rows if r["path"] in in_scan]
    # one row per track ID: identical audio in two places is one track on the server
    by_id: dict[str, dict] = {}
    for r in rows:
        by_id.setdefault(r["track_id"], r)
    present = sorted(by_id)

    last = db.execute("SELECT value FROM meta WHERE key = 'present_count'").fetchone()
    if last and not force and len(present) < (1 - SHRINK_LIMIT) * int(last[0]):
        raise PushError(f"present set shrank from {last[0]} to {len(present)} tracks (>{SHRINK_LIMIT:.0%}); "
                        "refusing to mark them gone (push.py --force if this is real)")

    pushed = dict(db.execute("SELECT track_id, sig FROM pushed"))
    wires = {tid: wire(r) for tid, r in by_id.items()}
    changed = [tid for tid, w in wires.items() if full or pushed.get(tid) != signature(w)]
    present_hash = hashlib.sha1("\n".join(present).encode()).hexdigest()
    last_hash = db.execute("SELECT value FROM meta WHERE key = 'present_hash'").fetchone()
    if not changed and last_hash and last_hash[0] == present_hash:
        print(f"push: nothing changed ({len(present)} tracks present)", flush=True)
        db.close()
        return {"uploaded": 0, "present": len(present), "gone": 0, "skipped": True}

    raw = np.stack([np.frombuffer(by_id[t]["embedding"], np.float16) for t in present]).astype(np.float32)
    import effnet

    effnet.ensure_models()
    classes = json.loads((effnet.MODELS / "discogs-effnet-bs64-1.json").read_text(encoding="utf-8"))["classes"]
    post(server, token, "/internal/projection", json.dumps(projection(raw, classes)).encode())

    for i in range(0, len(changed), BATCH):
        batch = [wires[t] for t in changed[i:i + BATCH]]
        post(server, token, "/internal/tracks", json.dumps({"tracks": batch}).encode())
        print(f"  uploaded {min(i + BATCH, len(changed))}/{len(changed)}", flush=True)

    res = json.loads(post(server, token, "/internal/commit", json.dumps({"present": present}).encode()))
    # record what the server now holds, only after the commit succeeded
    db.executemany("INSERT OR REPLACE INTO pushed(track_id, sig) VALUES (?, ?)",
                   [(t, signature(wires[t])) for t in changed])
    db.executemany("INSERT OR REPLACE INTO meta(key, value) VALUES (?, ?)",
                   [("present_count", str(len(present))), ("present_hash", present_hash)])
    db.commit()
    db.close()
    print(f"push: uploaded {len(changed)}, server has {res['tracks']} tracks, {res['artists']} artists "
          f"({res['gone']} marked gone)", flush=True)
    return {"uploaded": len(changed), "present": res["tracks"], "gone": res["gone"], "skipped": False}


def find_token() -> str:
    """The server's worker token: WORKER_TOKEN, else the file the server wrote (WORKER_TOKEN_FILE, in a container
    /worker/token, or /server-data/worker-token from an older compose file), else analyzer/.worker-token (gitignored, for a desktop run). "" when there is none."""
    token = os.environ.get("WORKER_TOKEN", "").strip()
    if token:
        return token
    for f in (os.environ.get("WORKER_TOKEN_FILE"), "/worker/token", "/server-data/worker-token", str(HERE / ".worker-token")):
        if f and os.path.isfile(f):
            token = Path(f).read_text(encoding="utf-8").strip()
            if token:
                return token
    return ""


def token_from_env() -> str:
    token = find_token()
    if not token:
        sys.exit("set WORKER_TOKEN or create analyzer/.worker-token (the server's worker token)")
    return token


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default=os.path.join(os.environ["DATA_DIR"], "features.sqlite") if os.environ.get("DATA_DIR") else str(HERE / "cache" / "features.sqlite"))
    ap.add_argument("--server", default=os.environ.get("SERVER_URL", "http://localhost:8080"))
    ap.add_argument("--force", action="store_true", help="push even if the present set shrank a lot")
    ap.add_argument("--full", action="store_true", help="re-upload every track, not just changed ones")
    args = ap.parse_args()
    try:
        run(args.server, token_from_env(), args.db, args.force, args.full)
    except PushError as e:
        sys.exit(f"push failed: {e}")


if __name__ == "__main__":
    main()
