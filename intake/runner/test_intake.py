"""The runner's tests: python3 -m unittest -v test_intake (from intake/runner). No network.

The end-to-end test (a run with INTAKE_AGENT=none) needs pwsh, ffmpeg and TagLibSharp, as in the image;
it is skipped where they are missing.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="intake-test-")
        self.lib = os.path.join(self.tmp, "music")
        self.inbox = os.path.join(self.tmp, "inbox")
        self.data = os.path.join(self.tmp, "data")
        for d in (self.lib, self.inbox, self.data):
            os.makedirs(d)
        self.saved = dict(os.environ)
        for k in list(os.environ):
            if k.startswith(("TELEGRAM_", "INTAKE_", "SCAN_")):
                del os.environ[k]
        os.environ.update(MUSIC_LIBRARY=self.lib, INTAKE_INBOX=self.inbox, INTAKE_DATA=self.data)
        import intake
        self.intake = intake

    def tearDown(self):
        os.environ.clear()
        os.environ.update(self.saved)
        shutil.rmtree(self.tmp, ignore_errors=True)

    def put(self, rel, data=b"x"):
        p = os.path.join(self.inbox, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, "wb") as f:
            f.write(data)
        return p

    def runner(self, **env):
        os.environ.update(env)
        return self.intake.Runner(self.intake.Config())


class InboxTest(Base):
    def test_ignored_names(self):
        self.put("Band - Album/01 - a.mp3")
        self.put(".runs/x/y.mp3")
        self.put("_parked/z.mp3")
        self.assertEqual(self.intake.inbox_items(self.intake.Config()), ["Band - Album"])

    def test_partial_downloads(self):
        self.put("A/01 - a.mp3")
        self.put("B/01 - b.mp3.part")
        self.assertFalse(self.intake.item_state(os.path.join(self.inbox, "A"))[3])
        self.assertTrue(self.intake.item_state(os.path.join(self.inbox, "B"))[3])

    def test_watcher_waits_until_settled(self):
        r = self.runner(INTAKE_SETTLE_MINUTES="10")
        self.put("A/01 - a.mp3")
        self.put("B/01 - b.mp3.part")
        t = time.time()
        self.assertEqual(r.watch_once(t), [])                 # first sight
        self.assertEqual(r.watch_once(t + 300), [])           # unchanged, not long enough
        self.put("A/02 - b.mp3", b"more")                     # still arriving: the clock restarts
        self.assertEqual(r.watch_once(t + 400), [])
        self.assertEqual(r.watch_once(t + 400 + 599), [])
        self.assertEqual(r.watch_once(t + 400 + 600), ["A"])  # B never: a partial download
        self.assertEqual(r.watch_once(t + 2000), [])          # taken once, then seen afresh

    def test_requests_merge(self):
        r = self.runner()
        r.request(["A"])
        r.request(["B"])
        self.assertEqual(r.take(), {"A", "B"})
        r.request(["A"])
        r.request(None)
        self.assertEqual(r.take(), "all")
        self.assertIsNone(r.take())


class PrepareTest(Base):
    def test_new_setup(self):
        shutil.rmtree(self.inbox)
        r = self.runner()
        r.prepare()
        for d in (self.inbox, r.cfg.runs, r.cfg.handoff, r.cfg.logs, r.cfg.triggers):
            self.assertTrue(os.path.isdir(d), d)
        self.assertEqual(self.intake.inbox_items(r.cfg), [])    # its own folders are hidden
        self.assertIsNone(r.library_problem())                  # an empty library is a new one, not a fault

    def test_existing_catalog_is_remembered(self):
        r = self.runner()
        os.makedirs(r.cfg.catalog)
        open(os.path.join(r.cfg.catalog, "tracks.csv"), "w").close()
        r.build_catalog(os.path.join(self.data, "catalog.log"))     # nothing to build, but noted
        os.remove(os.path.join(r.cfg.catalog, "tracks.csv"))
        self.assertIn("Is the library mounted?", r.library_problem())

    def test_lost_library(self):
        r = self.runner()
        open(os.path.join(self.data, "library-seen"), "w").close()   # it had a catalog once
        self.assertIn("Is the library mounted?", r.library_problem())
        os.makedirs(r.cfg.catalog)
        open(os.path.join(r.cfg.catalog, "tracks.csv"), "w").close()
        self.assertIsNone(r.library_problem())
        shutil.rmtree(self.lib)
        self.assertIn("missing", r.library_problem())


class BatchTest(Base):
    def test_clear_batch(self):
        r = self.runner()
        batch = os.path.join(self.inbox, ".runs", "run1")
        for rel in (".junk/x.nfo", ".held/Odd Thing/01.mp3", "Leftover/01.mp3", ".trim-plan.json"):
            p = os.path.join(batch, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            open(p, "w").close()
        os.makedirs(os.path.join(r.cfg.handoff, "Leftover"))   # taken: gets the run id
        left = r.clear_batch("run1", batch)
        self.assertEqual(sorted(left), [".trim-plan.json", "Leftover", "Odd Thing"])
        self.assertTrue(os.path.exists(os.path.join(self.lib, ".quarantine", "intake-junk", "run1", "x.nfo")))
        self.assertTrue(os.path.isdir(os.path.join(r.cfg.handoff, "Odd Thing")))
        self.assertTrue(os.path.isdir(os.path.join(r.cfg.handoff, "Leftover (run1)")))
        self.assertFalse(os.path.exists(batch))

    def test_prompt_policies(self):
        cases = [({}, "Nobody can be asked", "Decide every question yourself"),
                 ({"INTAKE_UNANSWERED": "handoff"}, "Nobody can be asked", "in .held/"),
                 ({"TELEGRAM_BOT_TOKEN": "t", "TELEGRAM_CHAT_ID": "1"}, "ask_user", "decide it yourself"),
                 ({"TELEGRAM_BOT_TOKEN": "t", "TELEGRAM_CHAT_ID": "1", "INTAKE_UNANSWERED": "handoff"},
                  "ask_user", "leave the item in .held/")]
        for env, *want in cases:
            for k in ("TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "INTAKE_UNANSWERED"):
                os.environ.pop(k, None)
            p = self.runner(**env).prompt("run1", "/inbox/.runs/run1")
            self.assertIn("UNATTENDED", p)
            for w in want:
                self.assertIn(w, p, env)

    def test_mcp_config(self):
        r = self.runner()
        with open(r.mcp_config()) as f:
            self.assertEqual(json.load(f), {"mcpServers": {}})
        r = self.runner(TELEGRAM_BOT_TOKEN="t", TELEGRAM_CHAT_ID="1", INTAKE_ASK_TIMEOUT_MIN="60")
        with open(r.mcp_config()) as f:
            srv = json.load(f)["mcpServers"]["intake-telegram"]
        self.assertEqual(srv["timeout"], 70 * 60 * 1000)
        self.assertEqual(srv["env"]["TELEGRAM_CHAT_ID"], "1")
        self.assertTrue(os.path.isfile(srv["args"][0]), srv["args"])


class HttpTest(Base):
    def test_trigger(self):
        r = self.runner(INTAKE_TRIGGER_TOKEN="secret", INTAKE_PORT="0")
        srv = self.intake.http_server(r)
        base = f"http://127.0.0.1:{srv.server_address[1]}"
        try:
            def call(path, method="GET", token=None, body=None):
                req = urllib.request.Request(base + path, method=method, data=body)
                if token:
                    req.add_header("Authorization", f"Bearer {token}")
                try:
                    with urllib.request.urlopen(req, timeout=5) as resp:
                        return resp.status, json.load(resp)
                except urllib.error.HTTPError as e:
                    return e.code, json.load(e)

            self.assertEqual(call("/healthz")[0], 200)
            self.assertEqual(call("/run", "POST")[0], 401)
            self.assertEqual(call("/run", "POST", "wrong")[0], 401)
            self.assertEqual(call("/status")[0], 401)
            self.assertEqual(call("/run", "POST", "secret", b'{"items": "nope"}')[0], 400)
            self.assertEqual(call("/run", "POST", "secret", b'{"items": ["A", "B"]}'), (202, {"queued": ["A", "B"]}))
            self.assertEqual(r.take(), {"A", "B"})
            self.assertEqual(call("/run", "POST", "secret")[0], 202)
            self.assertEqual(r.take(), "all")
            code, st = call("/status", token="secret")
            self.assertEqual((code, st["state"]), (200, "idle"))
        finally:
            srv.shutdown()
            srv.server_close()


class TelegramTest(Base):
    def test_chunks(self):
        import telegram
        text = "\n".join(f"line {i} " + "x" * 90 for i in range(200))
        chunks = telegram._chunks(text)
        self.assertGreater(len(chunks), 1)
        self.assertTrue(all(len(c) <= telegram.LIMIT for c in chunks))
        self.assertEqual("\n".join(chunks), text)
        self.assertTrue(all(len(c) <= telegram.LIMIT for c in telegram._chunks("y" * 10000)))

    def test_no_channel(self):
        import telegram
        with self.assertRaises(telegram.NoReplyChannel):
            telegram.ask("anything?")

    def test_mcp_server(self):
        p = subprocess.Popen([sys.executable, os.path.join(HERE, "ask_mcp.py")], stdin=subprocess.PIPE,
                             stdout=subprocess.PIPE, text=True, env=dict(os.environ))
        try:
            def rpc(msg):
                p.stdin.write(json.dumps(msg) + "\n")
                p.stdin.flush()
                return json.loads(p.stdout.readline())

            init = rpc({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-06-18"}})
            self.assertEqual(init["result"]["serverInfo"]["name"], "intake-telegram")
            p.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized"}) + "\n")
            tools = rpc({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
            self.assertEqual({t["name"] for t in tools["result"]["tools"]}, {"notify", "send_photo", "ask_user"})
            ans = rpc({"jsonrpc": "2.0", "id": 3, "method": "tools/call",
                       "params": {"name": "ask_user", "arguments": {"question": "Keep it?"}}})
            self.assertIn("NO REPLY CHANNEL", ans["result"]["content"][0]["text"])
        finally:
            p.stdin.close()
            p.wait(timeout=10)
            p.stdout.close()


def have_pipeline():
    scripts = os.path.join(os.path.dirname(HERE), "scripts")
    return (shutil.which("pwsh") and shutil.which("ffmpeg")
            and os.path.exists(os.path.join(scripts, "lib", "TagLibSharp.dll")))


@unittest.skipUnless(have_pipeline(), "needs pwsh, ffmpeg and TagLibSharp")
class EndToEndTest(Base):
    def test_pipeline_run(self):
        album = os.path.join(self.inbox, "Test Band - 2024 - First Album")
        os.makedirs(album)
        for i, title in enumerate(("Opening", "Closing"), 1):
            subprocess.run(["ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error", "-y", "-f", "lavfi",
                            "-i", "sine=frequency=440:duration=1", "-c:a", "libmp3lame", "-q:a", "9",
                            os.path.join(album, f"{i:02d} {title}.mp3")], check=True)
        self.put("Still Coming/01 - x.mp3.part")
        r = self.runner(INTAKE_AGENT="none", INTAKE_PIPELINE_FLAGS="-SkipArtistArtFetch -NoTrim")
        r.run("all")
        published = os.path.join(self.lib, "Test Band", "2024 First Album")
        self.assertEqual(sorted(os.listdir(published)), ["01 - Opening.mp3", "02 - Closing.mp3"])
        self.assertTrue(os.path.exists(os.path.join(self.lib, ".catalog", "tracks.csv")))
        self.assertTrue(r.last["ok"], r.last)
        self.assertEqual(self.intake.inbox_items(r.cfg), ["Still Coming"])      # a partial download stays
        self.assertEqual(os.listdir(os.path.join(self.inbox, ".runs")), [])     # the batch is gone
        self.assertEqual(os.listdir(r.cfg.handoff), [])                         # nothing handed off
        with open(r.last["summary"], encoding="utf-8") as f:
            summary = f.read()
        self.assertIn("1 album(s) added", summary)
        self.assertIn("Test Band", summary)

    def test_catalog_at_start(self):
        r = self.runner(INTAKE_AGENT="none")
        r.prepare()
        r.build_catalog(os.path.join(self.data, "catalog.log"))
        self.assertTrue(os.path.exists(os.path.join(self.lib, ".catalog", "tracks.csv")))
        self.assertTrue(os.path.exists(os.path.join(self.data, "library-seen")))

    def test_manual_intake_folder(self):
        scripts = os.path.join(os.path.dirname(HERE), "scripts")
        out = subprocess.run(["pwsh", "-NoProfile", "-File", os.path.join(scripts, "Process-Intake.ps1")],
                             capture_output=True, text=True, env=dict(os.environ))
        self.assertEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertTrue(os.path.isdir(os.path.join(self.lib, ".intake")))   # made for a new library
        self.assertIn("is empty", out.stdout)


if __name__ == "__main__":
    unittest.main()
