"""Offline tests for analyze.py and effnet.py: python -m unittest test_analyze"""
import os
import sqlite3
import tempfile
import unittest

import numpy as np

import analyze
import effnet


def _noop_init(known=frozenset()):
    pass


def _dies_on_bad(row: dict) -> dict:
    """Stands in for analyze_one in the workers: the process dies outright on a "bad" file, as under the OOM killer."""
    if "bad" in row["path"]:
        os._exit(1)
    return {"path": row["path"], "track_id": "t-" + row["path"], "size": 1, "reuse": False,
            "duration": 1.0, "lufs": -14.0, "peak": -1.0, "embedding": b"e", "styles": b"s", "error": None}


def _row(path: str) -> dict:
    return {"path": path, "size": 1, "mtime": "2026-11-08T00:00:00", "artist": "A", "album_path": "x",
            "album_folder": "x", "album": "B", "year": "2000", "kind": "Album", "disc": "1", "track_no": "1",
            "title": path, "genres": ""}


class MelSpectrogram(unittest.TestCase):
    def test_same_as_in_one_go(self):
        """The blockwise spectrogram (flat memory on long tracks) matches the whole-track computation."""
        x = (np.random.default_rng(1).standard_normal(effnet.SR * 70) * 0.1).astype(np.float32)  # > MEL_CHUNK frames
        pad = effnet.FRAME // 2
        y = np.concatenate([np.zeros(pad, np.float32), x, np.zeros(pad, np.float32)])
        n = 1 + (len(y) - effnet.FRAME) // effnet.HOP
        idx = np.arange(effnet.FRAME)[None, :] + effnet.HOP * np.arange(n)[:, None]
        power = np.abs(np.fft.rfft(y[idx] * effnet._window(), axis=1)).astype(np.float32) ** 2
        want = np.log10(1.0 + 10000.0 * (power @ effnet.mel_filters().T)).astype(np.float32)
        got = effnet.melspectrogram(x)
        self.assertEqual(got.shape, want.shape)
        self.assertLess(float(np.abs(got - want).max()), 1e-5)


class Projection(unittest.TestCase):
    def test_same_as_the_svd(self):
        """push.projection (PCA from the covariance, flat memory) gives the SVD's components, up to sign."""
        import base64
        import push
        rng = np.random.default_rng(2)
        raw = (rng.standard_normal((3000, 64)) @ rng.standard_normal((64, 1280))).astype(np.float32)
        x = push._norm(raw - raw.mean(axis=0))
        _, s, vt = np.linalg.svd(x - x.mean(axis=0), full_matrices=False)
        got = np.frombuffer(base64.b64decode(push.projection(raw, [], dim=32)["w"]), "<f4").reshape(1280, 32)
        cos = np.abs((vt[:32].T * got).sum(axis=0))
        self.assertGreater(float(cos.min()), 0.999)


class WorkerDeath(unittest.TestCase):
    def setUp(self):
        self.saved = analyze.analyze_one, analyze._init_worker
        analyze.analyze_one, analyze._init_worker = _dies_on_bad, _noop_init

    def tearDown(self):
        analyze.analyze_one, analyze._init_worker = self.saved

    def test_a_dead_worker_costs_one_file(self):
        """A file that kills its worker is recorded as an error; the rest are analyzed and the database is free."""
        with tempfile.TemporaryDirectory() as d:
            db = os.path.join(d, "f.sqlite")
            rows = [_row(f"m/{i}.mp3") for i in range(5)] + [_row("m/bad.mp3")] + [_row(f"m/{i}.mp3") for i in range(5, 9)]
            s = analyze.run(rows, db, "/unused", workers=1)
            self.assertEqual((s["analyzed"], s["errors"]), (9, 1))
            c = sqlite3.connect(db, timeout=0)
            err = dict(c.execute("SELECT path, error FROM tracks"))
            self.assertEqual(len(err), 10)
            self.assertIn("died", err.pop("m/bad.mp3"))
            self.assertTrue(all(e is None for e in err.values()))
            c.execute("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)")
            c.execute("INSERT INTO meta VALUES ('k', 'v')")  # not locked
            c.commit()
            c.close()


def _syncsafe(n: int) -> bytes:
    return bytes([n >> 21 & 0x7F, n >> 14 & 0x7F, n >> 7 & 0x7F, n & 0x7F])


def _flac(tags: bytes, frames: bytes, id3: bytes = b"") -> bytes:
    info = b"\x00" + (34).to_bytes(3, "big") + bytes(34)
    comment = b"\x84" + len(tags).to_bytes(3, "big") + tags
    return id3 + b"fLaC" + info + comment + frames


def _ogg_page(*packets: bytes) -> bytes:
    lacing, data = b"", b""
    for p in packets:
        n = len(p)
        lacing += b"\xff" * (n // 255) + bytes([n % 255])
        data += p
    return b"OggS" + bytes(22) + bytes([len(lacing)]) + lacing + data


class TrackID(unittest.TestCase):
    """The ID is the audio's: new tags (or pictures) leave it alone, other audio changes it."""

    def test_flac(self):
        frames = b"\xff\xf8" + bytes(range(200))
        a = analyze.track_id("a.flac", _flac(b"TITLE=one", frames))
        self.assertEqual(a, analyze.track_id("b.flac", _flac(b"TITLE=two, much longer" * 40, frames)))
        id3 = b"ID3\x03\x00\x00" + _syncsafe(5) + b"junk!"
        self.assertEqual(a, analyze.track_id("c.flac", _flac(b"x", frames, id3)))
        self.assertNotEqual(a, analyze.track_id("d.flac", _flac(b"TITLE=one", frames + b"\x01")))

    def test_ogg(self):
        audio = [bytes([i]) * 300 for i in range(1, 4)]
        def vorbis(comment: bytes) -> bytes:
            return _ogg_page(b"\x01vorbis" + bytes(20)) + _ogg_page(b"\x03vorbis" + comment, b"\x05vorbis" + bytes(30)) \
                + _ogg_page(*audio)
        a = analyze.track_id("a.ogg", vorbis(b"TITLE=one"))
        self.assertEqual(a, analyze.track_id("b.ogg", vorbis(b"TITLE=two" * 100)))
        opus = _ogg_page(b"OpusHead" + bytes(11)) + _ogg_page(b"OpusTags" + b"x" * 40) + _ogg_page(*audio)
        opus2 = _ogg_page(b"OpusHead" + bytes(11)) + _ogg_page(b"OpusTags" + b"y" * 400) + _ogg_page(*audio)
        self.assertEqual(analyze.track_id("a.opus", opus), analyze.track_id("b.opus", opus2))
        self.assertNotEqual(a, analyze.track_id("c.ogg", vorbis(b"TITLE=one")[:-1]))


class PathMigration(unittest.TestCase):
    def test_windows_paths_become_relative(self):
        """A cache from the Windows-catalog days keeps its analyses: only the paths change."""
        with tempfile.TemporaryDirectory() as d:
            db_path = os.path.join(d, "f.sqlite")
            db = analyze.open_db(db_path)
            db.execute("INSERT INTO tracks(path, track_id, size, mtime, artist, album_path, analyzer_version, analyzed_at) "
                       "VALUES (?, 't1', 1, 'm', 'A', ?, 1, '')", (r"M:\ABBA\2005 Mix & Hits\01 - Megamix.mp3",
                                                                r"ABBA\2005 Mix & Hits"))
            db.commit()
            db.close()
            db = analyze.open_db(db_path)
            self.assertEqual(db.execute("SELECT path, album_path, track_id FROM tracks").fetchall(),
                             [("ABBA/2005 Mix & Hits/01 - Megamix.mp3", "ABBA/2005 Mix & Hits", "t1")])
            db.close()


if __name__ == "__main__":
    unittest.main()
