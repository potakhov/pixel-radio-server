# CLAUDE.md

Pixel Radio is a self-hosted "personal station" radio over a home music library: stations seeded from a few artists,
steered by 👍/👎/skip, for a family. This repository is the server, its web player and the audio analyzer; it will be
public (MIT), so nothing about the owner's homelab, family or accounts belongs here.

## Sibling repositories

Check them out next to this one (`../pixel-radio-apps`, `../pixel-radio-website`):

- `pixel-radio-apps` (private): the Android, iPhone/CarPlay, Mac and Windows apps, the music intake, the homelab
  deployment, and the design notes. **The design and every decision so far: `../pixel-radio-apps/docs/design.md`; read
  it first.** The public summary is `docs/architecture.md`; keep code comments free of references to the private notes.
- `pixel-radio-website`: pixel-radio.app, static.
- The plan for making this server run anywhere: `../pixel-radio-apps/docs/open-source-plan.md`.

## Layout

- `cmd/pixel-radio`, `internal/…`: the Go server (stdlib-first; `go test -race ./...`, tests never touch the network).
  The web player is embedded from `internal/web/static` at build time: restart the server to see a change.
- `analyzer/`: the Python analyzer (Python 3.12, uv). `scan.py` walks the music folder (names from `tags`, or `folders`:
  an exact port of the intake's rules, which the homelab uses); `watch.py` is the service in the container, scanning
  when the server asks (`GET /internal/scan`); `analyze.py --gpu` runs a full re-analysis on a desktop.
- `art/`: Pixel the cat (the Pixel Radio brand): the three renders, the small emoji-style SVGs, and `make.py`, which writes
  every app icon and in-app picture for the web, the website and all four apps (it needs both sibling checkouts).
  Change a source, rerun it, never edit its outputs. The brand and the art are not under the code's MIT license.
- `deploy/`: a generic `compose.yaml`, `.env.example`, and the server image's entrypoint (drops root to `PUID:PGID`).
- `docs/`: configuration, reverse proxies, apps, architecture (all public).
- `.github/workflows/`: `image.yml` tests, then publishes `ghcr.io/potakhov/pixel-radio-server` for amd64 and arm64;
  `analyzer.yml` does the same for `pixel-radio-analyzer`. Tags: `edge` and `sha-<short>` on every push to `main`,
  `X.Y.Z`, `X.Y` and `latest` on a `vX.Y.Z` tag.

## Running

```bash
# dev server; DB in ./dev-data (gitignored); the first account: the setup code in its log, or `user add`
PORT=8088 DATA_DIR=./dev-data MUSIC_ROOT=/path/to/music WORKER_TOKEN=devtoken go run ./cmd/pixel-radio
echo 'password' | DATA_DIR=./dev-data go run ./cmd/pixel-radio user add NAME   # or interactive on a terminal

# analyzer (desktop): scan, analyze new/changed tracks on the GPU, then upload to the server
cd analyzer && uv run python analyze.py --gpu --workers 3 --music-root /path/to/music [--names folders]
SERVER_URL=http://localhost:8088 WORKER_TOKEN=devtoken uv run python push.py
```

- **The library** comes from the analyzer's scans: every `SCAN_INTERVAL`, on the webhook (`POST /api/scan` with
  `SCAN_TOKEN`) or an admin's "Scan now". Paths are relative to `MUSIC_ROOT` with `/` (migration 11 converted the old
  `M:\…` ones; `analyze.open_db` does the same for the analyzer's cache). Settings: `docs/configuration.md`.
- **First run:** with no accounts the server logs a setup code; the web's first-account form takes it (`/api/setup`).
- **Listening** (Account page): each account's last week and month, and suggested artists missing from
  the library (`internal/radio/stats.go`, from the artist graph). Admins see every account's in Family accounts.
- **Analyzer activity**: `watch.py` reports runs, failure streaks and recoveries to `POST /internal/activity`;
  any account reads them at `GET /api/activity`. Nothing in the server or the analyzer talks to Telegram or any other
  messenger: a bot that wants them signs in as an ordinary account.
- **Catalog page** (`#/catalog`, `internal/catalog`, `internal/web/static/catalog.js`): the whole collection by album,
  built from the library. Albums and artists open the library's own pages.
- `analyzer/graph.py`: the artist graph (MusicBrainz IDs confirmed by albums, plus ListenBrainz similar artists)
  behind wild-card picks, and the artist pages' bios (English Wikipedia through MusicBrainz → Wikidata) and genres
  (MusicBrainz). The analyzer service refreshes both daily. Stored Last.fm bios and similar lists are kept, never
  refreshed (its API became Pro-only).
- **Tuning on real data:** copy a live DB (online backup, never the file underneath a running server), then run
  `DATA_DIR=<copy dir> go run ./cmd/pixel-radio simulate -station ID -n 300`. It runs production picks with that station's
  real votes, on a simulated clock (`-every 20m` for an evening's pace), and logs nothing. It reports repeats per 100
  picks (songs already 👍, songs heard before); `-w 'up_self=1,song_fatigue=0'` runs it under other weights.
- **Judging a weight change against real votes:** `DATA_DIR=<copy dir> go run ./cmd/pixel-radio replay -station ID -v 'mine=w_up=0.7'`
  (`-sweep` tries every weight at ×0.5 and ×1.5, `-base legacy` replays under the pre-split vote model). It also runs on the
  tuning page. Read `net` against `noise±`: with a few dozen votes most differences are noise. Weights: `radio.Params`.
- The recommender exists twice: `analyzer/station.py` (tuning prototype, numpy) and `internal/radio` (production, Go).
  Change the algorithm in the prototype first, judge it with `station.py --seeds …`, then port. Keep weights in step.
- Embeddings reach the server as raw float16 1280-d plus a PCA projection (`push.py`, 128-d); the server projects at load.
- `/internal/*` is the analyzer's API: bearer `WORKER_TOKEN`, LAN-only, and refused outright when `CF-Connecting-IP` is present.
- Client address (`server.clientIP`): the rightmost `X-Forwarded-For` hop that is not one of `TRUSTED_PROXIES` (plus
  loopback); headers from anyone else are ignored. The session cookie is `Secure` when the request came over HTTPS
  (TLS, or a trusted proxy's `X-Forwarded-Proto`). Logins are limited per address (10/10 min) and per account name (20/h).
- The worker token: `WORKER_TOKEN`, else the file `WORKER_TOKEN_FILE` (default `$DATA_DIR/worker-token`; the compose
  file puts it in `./worker/token`), which the server creates. The analyzer mounts only that folder, read-only, never
  the server's data folder: it can't read the database.
