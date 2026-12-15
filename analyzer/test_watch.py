"""watch.py's reports to the server: what it posts, and that a server it can't reach never stops it."""

import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

import watch


class Server(BaseHTTPRequestHandler):
    got: list = []

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        Server.got.append((self.path, self.headers["Authorization"], json.loads(body)))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"id":1}')

    def log_message(self, *a):
        pass


class ReportTest(unittest.TestCase):
    def test_report(self):
        httpd = HTTPServer(("127.0.0.1", 0), Server)
        threading.Thread(target=httpd.serve_forever, daemon=True).start()
        try:
            watch.SERVER, watch.TOKEN = f"http://127.0.0.1:{httpd.server_port}", "wt"
            self.assertTrue(watch.report("analysis_done", added=3, removed=0))
            self.assertEqual(Server.got, [("/internal/activity", "Bearer wt",
                                           {"kind": "analysis_done", "data": {"added": 3, "removed": 0}})])
        finally:
            httpd.shutdown()
            httpd.server_close()
        # nobody listening any more: False, no exception
        self.assertFalse(watch.report("analysis_failed", error="x"))

    def test_albums(self):
        rows = [{"artist": "Tarja", "album": "My Winter Storm", "album_path": "p"}] * 3 + [
            {"artist": "Nightwish", "album": "", "album_path": "Nightwish/2004 Once"}]
        top, more = watch.albums(rows)
        self.assertEqual(top, [{"artist": "Tarja", "album": "My Winter Storm", "tracks": 3},
                               {"artist": "Nightwish", "album": "Nightwish/2004 Once", "tracks": 1}])
        self.assertEqual(more, 0)


if __name__ == "__main__":
    unittest.main()
