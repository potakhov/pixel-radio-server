"""Offline tests for graph.py's artist pages part: python -m unittest test_graph"""
import sqlite3
import tempfile
import unittest
from pathlib import Path

import graph


class Bio(unittest.TestCase):
    def test_clean_extract(self):
        raw = ("Tarja Soile Susanna Turunen Cabuli (born 17 August 1977) is a Finnish singer.\n"
               "She  started her solo career in 2006.\r\n\n")
        self.assertEqual(graph.clean_extract(raw),
                         "Tarja Soile Susanna Turunen Cabuli (born 17 August 1977) is a Finnish singer.\n\n"
                         "She started her solo career in 2006.")
        self.assertEqual(graph.clean_extract(""), "")

    def test_links(self):
        mb = {"relations": [
            {"type": "wikipedia", "url": {"resource": "https://en.wikipedia.org/wiki/Darkseed_(band)"}},
            {"type": "wikidata", "url": {"resource": "https://www.wikidata.org/wiki/Q1166023"}},
        ]}
        self.assertEqual(graph.wikidata_id(mb), "Q1166023")
        self.assertEqual(graph.enwiki_link(mb), "Darkseed (band)")
        other = {"relations": [{"type": "wikipedia", "url": {"resource": "https://de.wikipedia.org/wiki/Darkseed"}}]}
        self.assertIsNone(graph.enwiki_link(other))
        self.assertIsNone(graph.wikidata_id({}))

    def test_genres_strongest_first(self):
        mb = {"genres": [{"name": "metal", "count": 1}, {"name": "gothic metal", "count": 4}, {"count": 9}]}
        self.assertEqual(graph.mb_genres(mb), ["gothic metal", "metal"])

    def test_merge_keeps_what_the_sources_lack(self):
        lastfm = ("Old bio.", '["doom"]', "https://www.last.fm/music/X", "last.fm")
        # Wikipedia has an article: it wins, with MusicBrainz genres
        self.assertEqual(graph.merge_info(lastfm, "New.", "https://en.wikipedia.org/wiki/X", ["doom metal"]),
                         ("New.", ["doom metal"], "https://en.wikipedia.org/wiki/X", "wikipedia"))
        # no article and no genres: the Last.fm bio and tags stay
        self.assertEqual(graph.merge_info(lastfm, "", "", []), ("Old bio.", ["doom"], "https://www.last.fm/music/X", "last.fm"))
        # a new artist with nothing anywhere
        self.assertEqual(graph.merge_info(None, "", "", ["metal"]), ("", ["metal"], "", ""))

    def test_doc_keeps_library_artists(self):
        db = sqlite3.connect(":memory:")
        db.executescript(graph.SCHEMA)
        db.execute("INSERT INTO artist_info(name, bio, tags, url, source, fetched_at) "
                   "VALUES ('Tarja', 'Bio.', '[\"symphonic metal\"]', 'u', 'wikipedia', 1)")
        db.execute("INSERT INTO artist_info(name, bio, tags, url, source, fetched_at) VALUES ('Gone Band', 'Old.', '[]', 'u', 'last.fm', 1)")
        doc = graph.info_doc(db, {"Tarja": set()})
        self.assertEqual(doc["artists"], {"Tarja": {"bio": "Bio.", "tags": ["symphonic metal"], "url": "u", "source": "wikipedia"}})

    def test_open_db_marks_old_bios_as_lastfm(self):
        with tempfile.TemporaryDirectory() as d:
            path = str(Path(d) / "f.sqlite")
            db = sqlite3.connect(path)
            db.execute("CREATE TABLE artist_info (name TEXT PRIMARY KEY, bio TEXT NOT NULL, tags TEXT NOT NULL, "
                       "url TEXT NOT NULL, listeners INTEGER NOT NULL DEFAULT 0, fetched_at INTEGER NOT NULL)")
            db.execute("INSERT INTO artist_info VALUES ('A', 'Bio.', '[]', 'u', 5, 1), ('B', '', '[]', '', 0, 1)")
            db.commit()
            db.close()
            db = graph.open_db(path)
            self.assertEqual(dict(db.execute("SELECT name, source FROM artist_info")), {"A": "last.fm", "B": ""})
            db.close()


if __name__ == "__main__":
    unittest.main()


class Http(unittest.TestCase):
    """get_json: MusicBrainz's 503s (busy, or we're too fast) are waited out, as long as it asks."""

    def run_get(self, answers):
        import email.message
        import io
        import urllib.error
        from unittest import mock

        def opener(req, timeout=0):
            a = answers.pop(0)
            if isinstance(a, int):
                h = email.message.Message()
                if a == 503:
                    h["Retry-After"] = "2"
                raise urllib.error.HTTPError(req.full_url, a, "x", h, io.BytesIO(b""))
            return io.BytesIO(a)

        sleeps = []
        with mock.patch("urllib.request.urlopen", opener), mock.patch("time.sleep", sleeps.append):
            out = graph.get_json("https://example.invalid/ws/2/artist", min_gap=0)
        return out, sleeps

    def test_waits_as_asked_then_succeeds(self):
        out, sleeps = self.run_get([503, 503, 503, b'{"ok": 1}'])
        self.assertEqual(out, {"ok": 1})
        self.assertEqual(sleeps, [2.0, 2.0, 2.0])

    def test_backs_off_without_retry_after(self):
        out, sleeps = self.run_get([502, 502, b'{"ok": 1}'])
        self.assertEqual(out, {"ok": 1})
        self.assertEqual(sleeps, [5.0, 10.0])

    def test_gives_up_after_five(self):
        from urllib.error import HTTPError
        with self.assertRaises(HTTPError):
            self.run_get([503] * 5)

    def test_not_found_is_none(self):
        self.assertEqual(self.run_get([404])[0], None)
