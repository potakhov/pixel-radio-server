"""The analysis: every scanned track's EffNet embedding, styles and loudness, kept in features.sqlite.

    uv run python analyze.py --music-root /path/to/music [--names tags|folders] [--db cache/features.sqlite]
                             [--workers 5] [--artist NAME ...] [--limit N] [--gpu]

It scans the music folder (scan.py), then analyzes what's new or changed. Each file is read exactly once: the bytes
are hashed for the track ID and piped to ffmpeg, whose single decode feeds both loudness (full rate, stereo) and
EffNet (16 kHz mono). A file whose audio hash is already analyzed (renamed, retagged) reuses those features without
decoding. Paths are kept relative to the music folder, so a desktop run over a mounted share and the server's
container agree.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import sqlite3
import struct
import subprocess
import sys
import time
from concurrent.futures import ProcessPoolExecutor, as_completed
from concurrent.futures.process import BrokenProcessPool
from pathlib import Path

# onnxruntime makes outbound telemetry connections unless this is set before it is imported
# (also inherited by worker processes). The analyzer shouldn't phone home.
os.environ.setdefault("ORT_DISABLE_TELEMETRY", "1")

import numpy as np

ANALYZER_VERSION = 2  # 2: Essentia-exact downmix (L+R)/2
HERE = Path(__file__).parent

SCHEMA = """
CREATE TABLE IF NOT EXISTS tracks (
  path        TEXT PRIMARY KEY,   -- under the music folder, forward slashes
  track_id    TEXT NOT NULL,      -- sha1 of audio payload (tags excluded)
  size        INTEGER NOT NULL,
  mtime       TEXT NOT NULL,
  artist      TEXT, album_path TEXT, album_folder TEXT, album TEXT, year TEXT, kind TEXT,
  disc        TEXT, track_no TEXT, title TEXT, genres TEXT,
  duration    REAL,
  lufs        REAL,               -- EBU R128 integrated loudness
  peak        REAL,               -- sample peak, dBFS
  embedding   BLOB,               -- float16[1280], Discogs-EffNet mean over patches
  styles      BLOB,               -- float16[400], Discogs style probabilities, mean
  analyzer_version INTEGER NOT NULL,
  analyzed_at TEXT NOT NULL,
  error       TEXT
);
CREATE INDEX IF NOT EXISTS tracks_track_id ON tracks(track_id);
CREATE INDEX IF NOT EXISTS tracks_artist ON tracks(artist);
"""


# ---------------------------------------------------------------- track identity

def _syncsafe(b: bytes) -> int:
    return (b[0] << 21) | (b[1] << 14) | (b[2] << 7) | b[3]


def mp3_payload(data: bytes) -> bytes:
    """MP3 bytes without ID3v2 (possibly several), APEv2 and ID3v1 tags."""
    start, end = 0, len(data)
    while data[start:start + 3] == b"ID3" and end - start > 10:
        flags = data[start + 5]
        size = _syncsafe(data[start + 6:start + 10]) + 10 + (10 if flags & 0x10 else 0)
        start += size
    if end - start >= 128 and data[end - 128:end - 125] == b"TAG":
        end -= 128
    if end - start >= 32 and data[end - 32:end - 24] == b"APETAGEX":
        tag_size = struct.unpack("<I", data[end - 20:end - 16])[0]
        has_header = struct.unpack("<I", data[end - 12:end - 8])[0] & 0x80000000
        end -= tag_size + (32 if has_header else 0)
    return data[start + _info_frame_len(data, start):end]


_BITRATES = {  # Layer III, kbps
    1: [0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0],
    2: [0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0],
}
_RATES = {3: [44100, 48000, 32000], 2: [22050, 24000, 16000], 0: [11025, 12000, 8000]}


def _info_frame_len(data: bytes, i: int) -> int:
    """Length of a leading Xing/Info/VBRI frame at `i`, else 0. Muxers rewrite it (ffmpeg's does),
    so it is not part of the audio identity."""
    if len(data) < i + 4 or data[i] != 0xFF or (data[i + 1] & 0xE0) != 0xE0:
        return 0
    ver = (data[i + 1] >> 3) & 3          # 3 = MPEG1, 2 = MPEG2, 0 = MPEG2.5
    layer = (data[i + 1] >> 1) & 3        # 1 = Layer III
    br_idx, sr_idx, pad = data[i + 2] >> 4, (data[i + 2] >> 2) & 3, (data[i + 2] >> 1) & 1
    if layer != 1 or ver == 1 or sr_idx == 3:
        return 0
    kbps = _BITRATES[1 if ver == 3 else 2][br_idx]
    if not kbps:
        return 0
    length = (144 if ver == 3 else 72) * kbps * 1000 // _RATES[ver][sr_idx] + pad
    head = data[i + 4:i + 4 + 40]
    return length if (b"Xing" in head or b"Info" in head or b"VBRI" in head) else 0


def mp4_payload(data: bytes) -> bytes:
    """Concatenated `mdat` atoms of an MP4/M4A (metadata lives in `moov`)."""
    out, i = [], 0
    while i + 8 <= len(data):
        size, kind = struct.unpack(">I4s", data[i:i + 8])
        hdr = 8
        if size == 1:
            size = struct.unpack(">Q", data[i + 8:i + 16])[0]
            hdr = 16
        elif size == 0:
            size = len(data) - i
        if size < hdr:
            break
        if kind == b"mdat":
            out.append(data[i + hdr:i + size])
        i += size
    return b"".join(out) or data


def flac_payload(data: bytes) -> bytes:
    """FLAC frames: without a leading ID3v2 tag, the metadata blocks (tags, pictures, padding) and a trailing ID3v1."""
    start, end = 0, len(data)
    while data[start:start + 3] == b"ID3" and end - start > 10:
        start += _syncsafe(data[start + 6:start + 10]) + 10
    if data[start:start + 4] != b"fLaC":
        return data
    i = start + 4
    while i + 4 <= end:
        last, n = data[i] & 0x80, int.from_bytes(data[i + 1:i + 4], "big")
        i += 4 + n
        if last:
            break
    if end - i >= 128 and data[end - 128:end - 125] == b"TAG":
        end -= 128
    return data[i:end]


def ogg_payload(data: bytes) -> bytes:
    """Ogg (Vorbis, Opus): the audio packets' bytes, without the header packets (the comment header holds the tags)
    and without page headers (their sequence numbers shift when the tags grow by a page)."""
    out, i, packets, headers, cur = [], 0, 0, None, 0
    while i + 27 <= len(data) and data[i:i + 4] == b"OggS":
        nseg = data[i + 26]
        lacing = data[i + 27:i + 27 + nseg]
        body = i + 27 + nseg
        if headers is None:
            first = data[body:body + 8]
            headers = 2 if first.startswith(b"OpusHead") else 3
        k = body
        for l in lacing:
            if packets >= headers:
                out.append(data[k:k + l])
            k += l
            if l < 255:
                packets += 1
        i = body + sum(lacing)
    return b"".join(out) if out else data


def track_id(path: str, data: bytes) -> str:
    ext = os.path.splitext(path)[1].lower()
    if ext in (".m4a", ".mp4"):
        payload = mp4_payload(data)
    elif ext == ".flac":
        payload = flac_payload(data)
    elif ext in (".ogg", ".oga", ".opus"):
        payload = ogg_payload(data)
    else:
        payload = mp3_payload(data)
    return hashlib.sha1(payload).hexdigest()


# ---------------------------------------------------------------- per-track work (worker process)

_net = None


_known = set()


def _init_worker(known=frozenset()):
    global _net, _known
    import onnxruntime as ort

    _known = set(known)

    ort.set_default_logger_severity(3)
    sys.path.insert(0, str(HERE))
    from effnet import EffNet

    providers = (["CUDAExecutionProvider", "CPUExecutionProvider"] if os.environ.get("ANALYZER_GPU") == "1"
                 else ["CPUExecutionProvider"])
    _net = EffNet(providers=providers, threads=int(os.environ.get("ANALYZER_THREADS", "2")))


_LUFS_RE = re.compile(r"I:\s+(-?[\d.]+|-inf) LUFS")
_PEAK_RE = re.compile(r"Peak:\s+(-?[\d.]+|-inf) dBFS")


def decode(data: bytes, path: str) -> tuple[np.ndarray, float | None, float | None]:
    """One ffmpeg pass: EBU R128 integrated loudness and sample peak measured at the native rate,
    and the audio returned as 16 kHz mono float32 for EffNet (mono sources are upmixed to two equal
    channels first, so the average leaves them unchanged). MP4 is decoded from the path,
    since its moov atom may trail the data and a pipe can't seek."""
    from effnet import SR

    mp4 = path.lower().endswith((".m4a", ".mp4"))
    proc = subprocess.run(
        ["ffmpeg", "-nostdin", "-hide_banner", "-nostats", "-v", "info", "-i", path if mp4 else "pipe:0",
         "-map", "0:a:0", "-af", "ebur128=framelog=quiet:peak=sample", "-ac", "2", "-ar", str(SR),
         "-f", "f32le", "-"],
        input=None if mp4 else data, capture_output=True,
    )
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.decode("utf-8", "replace").strip().splitlines()[-1][:300])
    err = proc.stderr.decode("utf-8", "replace")
    summary = err[err.rfind("Summary:"):]

    def num(rx):
        m = rx.search(summary)
        return None if not m or m.group(1) == "-inf" else float(m.group(1))

    # Downmix as Essentia's MonoLoader does, (L+R)/2. ffmpeg's own "-ac 1" comes out 3 dB hotter,
    # which moves the log-mel input off what the model was trained on (cosine 0.94 vs 1.0).
    stereo = np.frombuffer(proc.stdout, dtype=np.float32).reshape(-1, 2)
    return stereo.mean(axis=1).astype(np.float32), num(_LUFS_RE), num(_PEAK_RE)


def analyze_one(row: dict) -> dict:
    from effnet import SR, melspectrogram, patches

    path = row["path"]
    local = row.get("_local", path)
    res = {"path": path, "track_id": "", "size": 0, "reuse": False}
    try:
        data = Path(local).read_bytes()  # the file can vanish between the scan and the read
        res.update(track_id=track_id(path, data), size=len(data))
        if res["track_id"] in _known:  # same audio already analyzed under another path or tags
            res.update(reuse=True, error=None)
            return res
        mono16, lufs, peak = decode(data, local)
        if len(mono16) < SR:  # under a second: nothing useful to say
            raise ValueError("audio shorter than 1 s")
        emb, sty = _net.run(patches(melspectrogram(mono16)))
        res.update(
            duration=len(mono16) / SR, lufs=lufs, peak=peak,
            embedding=emb.mean(axis=0).astype(np.float16).tobytes(),
            styles=sty.mean(axis=0).astype(np.float16).tobytes(), error=None,
        )
    except Exception as e:  # keep going; the row records why
        res.update(duration=None, lufs=None, peak=None, embedding=None, styles=None,
                   error=f"{type(e).__name__}: {e}"[:500])
    return res


# ---------------------------------------------------------------- driver

def local_path(path: str, music_root: str) -> str:
    """A track's path (Artist/Album/file.mp3) on this machine."""
    return os.path.join(music_root, *[x for x in path.split("/") if x])


def _rel(p: str | None) -> str | None:
    """A Windows catalog path (M:\\Artist\\Album\\file.mp3) as the scanner writes it (Artist/Album/file.mp3)."""
    if p is None:
        return None
    if len(p) >= 3 and p[1] == ":" and p[2] in "\\/":
        p = p[3:]
    return p.replace("\\", "/").strip("/")


def open_db(path: str) -> sqlite3.Connection:
    Path(path).parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(path, timeout=60)  # the watcher and a run share the file; wait out each other's writes
    db.execute("PRAGMA journal_mode=WAL")
    db.executescript(SCHEMA)
    cols = {r[1] for r in db.execute("PRAGMA table_info(tracks)")}
    if "album_folder" not in cols:
        db.execute("ALTER TABLE tracks ADD COLUMN album_folder TEXT")
    # Databases from the Windows catalog's days keep M:\… paths: make them relative once, so nothing is re-analyzed.
    old = db.execute("SELECT path, album_path FROM tracks WHERE path GLOB '[A-Za-z]:[\\/]*'").fetchall()
    if old:
        with db:
            db.executemany("UPDATE OR REPLACE tracks SET path = ?, album_path = ? WHERE path = ?",
                           [(_rel(p), _rel(ap), p) for p, ap in old])
    return db


def _done(db: sqlite3.Connection) -> set[tuple[str, int, str]]:
    return {(p, s, m) for p, s, m in db.execute(
        "SELECT path, size, mtime FROM tracks WHERE analyzer_version = ? AND error IS NULL", (ANALYZER_VERSION,))}


def pending(rows: list[dict], db_path: str) -> list[dict]:
    """The scanned rows run() would analyze, without analyzing anything (for the 'starting' notice)."""
    db = open_db(db_path)
    done = _done(db)
    db.close()
    return [r for r in rows if (r["path"], r["size"], r["mtime"]) not in done]


def run(rows: list[dict], db_path: str, music_root: str, workers: int = 1, gpu: bool = False,
        artists: list[str] | None = None, limit: int | None = None) -> dict:
    """Analyze every scanned row (scan.scan) that isn't up to date. Returns counts."""
    db = open_db(db_path)
    if artists:
        want = {a.casefold() for a in artists}
        rows = [r for r in rows if r["artist"].casefold() in want]

    done = _done(db)
    todo = [r for r in rows if (r["path"], r["size"], r["mtime"]) not in done]
    # unchanged files: keep their names up to date (a retag, a renamed folder) without analyzing them again
    with db:
        db.executemany("""UPDATE tracks SET artist=?, album_path=?, album_folder=?, album=?, year=?, kind=?, disc=?,
            track_no=?, title=?, genres=? WHERE path=?""",
                       [(r["artist"], r["album_path"], r["album_folder"], r["album"], r["year"], r["kind"], r["disc"],
                         r["track_no"], r["title"], r["genres"], r["path"]) for r in rows
                        if (r["path"], r["size"], r["mtime"]) in done])
    if limit:
        todo = todo[:limit]
    summary = {"scanned": len(rows), "todo": len(todo), "analyzed": 0, "reused": 0, "errors": 0}
    print(f"{len(rows)} tracks, {len(rows) - len(todo)} up to date, {len(todo)} to analyze "
          f"with {workers} workers", flush=True)
    if not todo:
        db.close()
        return summary

    # Keep each worker's ONNX session to two threads so workers don't fight over cores.
    os.environ.setdefault("ANALYZER_THREADS", "2")
    if gpu:
        os.environ["ANALYZER_GPU"] = "1"
    known = frozenset(t for (t,) in db.execute(
        "SELECT DISTINCT track_id FROM tracks WHERE analyzer_version = ? AND error IS NULL AND embedding IS NOT NULL",
        (ANALYZER_VERSION,)))
    for r in todo:
        r["_local"] = local_path(r["path"], music_root)
    by_path = {r["path"]: r for r in todo}
    t0, n = time.time(), 0
    insert = """INSERT OR REPLACE INTO tracks
      (path, track_id, size, mtime, artist, album_path, album_folder, album, year, kind, disc, track_no, title,
       genres, duration, lufs, peak, embedding, styles, analyzer_version, analyzed_at, error)
      VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"""

    def record(res: dict) -> None:
        nonlocal n
        r = by_path[res["path"]]
        if res["reuse"]:
            src = db.execute("""SELECT duration, lufs, peak, embedding, styles FROM tracks
                WHERE track_id = ? AND analyzer_version = ? AND error IS NULL AND embedding IS NOT NULL LIMIT 1""",
                             (res["track_id"], ANALYZER_VERSION)).fetchone()
            if src:
                res.update(duration=src[0], lufs=src[1], peak=src[2], embedding=src[3], styles=src[4])
                summary["reused"] += 1
            else:
                res.update(duration=None, lufs=None, peak=None, embedding=None, styles=None,
                           error="reuse source vanished; re-analyzed next run")
        else:
            summary["analyzed"] += res["error"] is None
        db.execute(insert, (
            res["path"], res["track_id"], res["size"], r["mtime"], r["artist"], r["album_path"], r["album_folder"],
            r["album"], r["year"], r["kind"], r["disc"], r["track_no"], r["title"],
            r["genres"], res["duration"], res["lufs"], res["peak"], res["embedding"], res["styles"],
            ANALYZER_VERSION, time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), res["error"],
        ))
        n += 1
        summary["errors"] += res["error"] is not None
        if res["error"]:
            print(f"  error: {res['path']}: {res['error']}", flush=True)
        if n % 50 == 0 or n == len(todo):
            db.commit()
            rate = n / (time.time() - t0)
            eta = (len(todo) - n) / rate if rate else 0
            print(f"{n}/{len(todo)}  {rate:.1f} tracks/s  errors {summary['errors']}  eta {eta / 60:.0f} min",
                  flush=True)

    # A worker that dies (the kernel's OOM killer, a crash in a native library) breaks the whole pool. The
    # files it was on are recorded as errors, so one bad file can't stall the rest forever, and the others
    # go to a fresh pool. Errors are retried on the next scan.
    remaining = todo
    try:
        while remaining:
            with ProcessPoolExecutor(max_workers=workers, initializer=_init_worker, initargs=(known,)) as pool:
                futures = {pool.submit(analyze_one, r): r for r in remaining}
                finished = set()
                try:
                    for fut in as_completed(futures):
                        record(fut.result())
                        finished.add(futures[fut]["path"])
                    remaining = []
                except BrokenProcessPool:
                    for fut, r in futures.items():  # results that came back but weren't collected yet
                        if r["path"] not in finished and fut.done() and not fut.cancelled() \
                                and fut.exception() is None:
                            record(fut.result())
                            finished.add(r["path"])
                    left = [r for r in remaining if r["path"] not in finished]
                    # submitted in order and taken in order, so the oldest unfinished ones were running
                    suspects, remaining = left[:workers], left[workers:]
                    for r in suspects:
                        record({"path": r["path"], "track_id": "", "size": r["size"],
                                "reuse": False, "duration": None, "lufs": None, "peak": None, "embedding": None,
                                "styles": None, "error": "the analysis process died on this file (out of memory?)"})
    finally:  # keep what was done, and never leave the database locked
        db.commit()
        db.close()
    return summary


def main():
    import scan

    ap = argparse.ArgumentParser()
    ap.add_argument("--music-root", default=os.environ.get("MUSIC_ROOT"), required="MUSIC_ROOT" not in os.environ,
                    help="the music folder (default: MUSIC_ROOT)")
    ap.add_argument("--names", choices=scan.NAMES, default=os.environ.get("SCAN_NAMES", "tags"),
                    help="where artist, album and title come from (see scan.py)")
    ap.add_argument("--db", default=os.path.join(os.environ["DATA_DIR"], "features.sqlite") if os.environ.get("DATA_DIR") else str(HERE / "cache" / "features.sqlite"))
    ap.add_argument("--workers", type=int, default=max(1, (os.cpu_count() or 4) // 2 - 1))
    ap.add_argument("--artist", action="append", help="only these artists (repeatable)")
    ap.add_argument("--limit", type=int)
    ap.add_argument("--gpu", action="store_true", help="run EffNet on CUDA (needs onnxruntime-gpu[cuda,cudnn])")
    args = ap.parse_args()
    found = scan.scan(args.music_root, args.db, args.names)
    run(found.rows, args.db, args.music_root, args.workers, args.gpu, args.artist, args.limit)


if __name__ == "__main__":
    main()
