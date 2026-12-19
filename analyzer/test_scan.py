"""scan.py: names from folders (the intake's rules) and from tags, the cache, and files still being copied."""

import os
import shutil
import subprocess
import tempfile
import time
import unittest

import scan


def touch(root: str, rel: str, data: bytes = b"x") -> str:
    p = os.path.join(root, *rel.split("/"))
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, "wb") as f:
        f.write(data)
    return p


class Names(unittest.TestCase):
    def test_album_folders(self):
        cases = {
            "2005 Mix & Hits": (2005, "Mix & Hits"),
            "1996 (2016) - Black Earth": (1996, "Black Earth"),
            "[1999] - Dark": (1999, "Dark"),
            "2001 - Last Fair Deal": (2001, "Last Fair Deal"),
            "Tarja - 2007 - My Winter Storm": (2007, "My Winter Storm"),
            "Tarja - Act I (2012)": (2012, "Act I"),
            "03. Ghost Love Score (2004) (Live) (Remastered)": (2004, "Ghost Love Score (Live) (Remastered)"),
            "Greatest Hits": (None, "Greatest Hits"),
        }
        for folder, want in cases.items():
            self.assertEqual(scan.parse_album_folder(folder, "Tarja"), want, folder)

    def test_album_as_shown(self):
        cases = {
            "Tarja/2007 My Winter Storm": "Tarja/2007 My Winter Storm",
            # a bonus disc or a box set's part in a folder of its own joins its album
            "Ost+Front/2016 Ultra/2016 Ultra Tontrager A": "Ost+Front/2016 Ultra",
            "Arch Enemy/1996 Black Earth/1996 Black Earth Disc Two": "Arch Enemy/1996 Black Earth",
            # grouping folders above the album: each album stays its own
            "Tarja/Live Albums/2012 Act I": "Tarja/Live Albums/2012 Act I",
            "ГрОб/Гражданская Оборона/1987 Мышеловка (Мистерия)": "ГрОб/Гражданская Оборона/1987 Мышеловка (Мистерия)",
            # no year anywhere: the album's own folder
            "Tarja/Rarities/Greatest Hits": "Tarja/Rarities/Greatest Hits",
        }
        for path, want in cases.items():
            self.assertEqual(scan.album_folder(path), want, path)

    def test_kinds(self):
        self.assertEqual(scan.classify_kind("2010 Storm (EP)"), "EP")
        self.assertEqual(scan.classify_kind("2010 Storm [Single]"), "Single")
        self.assertEqual(scan.classify_kind("2010 Storm", "Singles & EPs"), "EP")
        self.assertEqual(scan.classify_kind("2010 Storm", "03. Singles"), "Single")
        self.assertEqual(scan.classify_kind("2010 Storm", "Live Albums"), "Live")
        self.assertEqual(scan.classify_kind("2010 Storm", "Compilations"), "Compilation")
        self.assertEqual(scan.classify_kind("2010 Storm (Live)"), "Live")
        self.assertEqual(scan.classify_kind("2010 Storm"), "Album")

    def test_tracks_and_discs(self):
        self.assertEqual(scan.parse_track_name("07 - Ghost Love Score"), (7, "Ghost Love Score"))
        self.assertEqual(scan.parse_track_name("Intro"), (None, "Intro"))
        self.assertEqual(scan.disc_of("CD 2/01 - x.mp3"), 2)
        self.assertEqual(scan.disc_of("Disc II/01 - x.mp3"), 2)
        self.assertEqual(scan.disc_of("Диск Three/01 - x.mp3"), 3)
        self.assertIsNone(scan.disc_of("01 - x.mp3"))

    def test_cyrillic_in_the_old_windows_code_page(self):
        self.assertEqual(scan.repair_cyrillic("Îñòàíîâèòü âðåìÿ"), "Остановить время")
        for name in ("Hämatom", "L'Âme Immortelle", "Skálmöld", "Stormblåst MMV", "Ihr Wolltet Spaß", "Legión",
                     "Остановить время", "ABBA", ""):
            self.assertEqual(scan.repair_cyrillic(name), name)

    def test_genres(self):
        self.assertEqual(scan.split_genres(["Metal; Gothic Metal", "metal/Symphonic"]), ["Metal", "Gothic Metal", "Symphonic"])

    def test_mtime_like_dotnet(self):
        self.assertEqual(scan.mtime_text(1_789_000_000_055_679_400), "2026-09-10T00:26:40.0556794Z")


class FolderScan(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.db = os.path.join(tempfile.mkdtemp(), "f.sqlite")
        for rel in [
            "Tarja/2007 My Winter Storm/01 - Ite, Missa Est.mp3",
            "Tarja/2007 My Winter Storm/Covers/front.jpg",
            "Tarja/2007 My Winter Storm/@eaDir/01 - Ite, Missa Est.mp3",  # the NAS's thumbnails folder
            "Tarja/Live Albums/2012 Act I/CD 1/01 - Intro.mp3",
            "Tarja/Live Albums/2012 Act I/CD 2/01 - Outro.m4a",
            "Tarja/Live Albums/2012 Act I/Covers/front.jpg",
            "Tarja/2010 Storm (EP)/01 - Storm.flac",
            "Tarja/loose.mp3",  # right in the artist's folder: not an album
            "_catalog/x.mp3",
            "@eaDir/y.mp3",
        ]:
            touch(self.root, rel)

    def tearDown(self):
        shutil.rmtree(self.root, ignore_errors=True)
        shutil.rmtree(os.path.dirname(self.db), ignore_errors=True)

    def test_scan(self):
        res = scan.scan(self.root, self.db, "folders", settle=0)
        rows = {r["path"]: r for r in res.rows}
        self.assertEqual(sorted(rows), ["Tarja/2007 My Winter Storm/01 - Ite, Missa Est.mp3",
                                        "Tarja/2010 Storm (EP)/01 - Storm.flac",
                                        "Tarja/Live Albums/2012 Act I/CD 1/01 - Intro.mp3",
                                        "Tarja/Live Albums/2012 Act I/CD 2/01 - Outro.m4a"])
        r = rows["Tarja/Live Albums/2012 Act I/CD 2/01 - Outro.m4a"]
        self.assertEqual((r["artist"], r["album_path"], r["album_folder"], r["album"], r["year"], r["kind"], r["disc"],
                          r["track_no"], r["title"]),
                         ("Tarja", "Tarja/Live Albums/2012 Act I", "Tarja/Live Albums/2012 Act I", "Act I", "2012", "Live", "2",
                          "1", "Outro"))
        r = rows["Tarja/2010 Storm (EP)/01 - Storm.flac"]
        self.assertEqual((r["album"], r["kind"], r["disc"]), ("Storm (EP)", "EP", ""))
        self.assertEqual(res.unreadable, 4)  # not real audio: named from the folders anyway

    def test_files_still_copying_wait(self):
        res = scan.scan(self.root, self.db, "folders", settle=3600)
        self.assertEqual((len(res.rows), res.recent), (0, 4))

    def test_missing_root(self):
        with self.assertRaises(RuntimeError):
            scan.scan(os.path.join(self.root, "nope"), self.db)


@unittest.skipUnless(shutil.which("ffmpeg"), "needs ffmpeg")
class TagScan(unittest.TestCase):
    def test_tags_win(self):
        from mutagen.easyid3 import EasyID3

        root = tempfile.mkdtemp()
        db = os.path.join(tempfile.mkdtemp(), "f.sqlite")
        try:
            p = touch(root, "Downloads/Some Folder/CD 2/track03.mp3")
            subprocess.run(["ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100", "-t", "0.5", p],
                           check=True)
            t = EasyID3()
            t.update({"artist": "Tarja feat. Someone", "albumartist": "Tarja", "album": "My Winter Storm",
                      "date": "2007-11-19", "title": "Ite, Missa Est", "tracknumber": "3/12", "discnumber": "2/2",
                      "genre": "Symphonic Metal"})
            t.save(p)
            bare = touch(root, "Loose/2001 Last Fair Deal/05 - Untagged.mp3")
            subprocess.run(["ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100", "-t", "0.5", bare],
                           check=True)
            res = scan.scan(root, db, "tags", settle=0)
            rows = {r["path"]: r for r in res.rows}
            r = rows["Downloads/Some Folder/CD 2/track03.mp3"]
            self.assertEqual((r["artist"], r["album_path"], r["album"], r["year"], r["disc"], r["track_no"], r["title"],
                              r["genres"], r["kind"]),
                             ("Tarja", "Downloads/Some Folder", "My Winter Storm", "2007", "2", "3", "Ite, Missa Est",
                              "Symphonic Metal", "Album"))
            r = rows["Loose/2001 Last Fair Deal/05 - Untagged.mp3"]
            self.assertEqual((r["artist"], r["album"], r["year"], r["track_no"], r["title"]),
                             ("Loose", "Last Fair Deal", "2001", "5", "Untagged"))
            # a second scan reads the tags from the cache; a retag is noticed by the file's time
            os.utime(p, (time.time() - 10, time.time() - 10))
            t["title"] = "Retitled"
            t.save(p)
            rows = {r["path"]: r for r in scan.scan(root, db, "tags", settle=0).rows}
            self.assertEqual(rows["Downloads/Some Folder/CD 2/track03.mp3"]["title"], "Retitled")
        finally:
            shutil.rmtree(root, ignore_errors=True)
            shutil.rmtree(os.path.dirname(db), ignore_errors=True)


if __name__ == "__main__":
    unittest.main()
