# Configuration

Both containers are configured by environment variables; `deploy/compose.yaml` passes the common ones from
`deploy/.env`.

## Server (`pixel-radio`)

| Variable | Default | |
|---|---|---|
| `MUSIC_ROOT` | `/music` | The music folder. Mount it read-only: the server never writes there. |
| `DATA_DIR` | `/data` | The database, the worker token, cached covers. Keep it on a local disk (SQLite doesn't like network file systems). |
| `PUID`, `PGID` | `1000` | The user the server runs as; the data folder is made theirs at start. |
| `PORT` | `8080` | |
| `TZ` | `UTC` | Time zone, for the listening stats. |
| `SCAN_INTERVAL` | `1h` | How often the analyzer is asked to scan the music folder: `30m`, `6h`, … (at least `1m`). `off` (or `0`): only when asked. |
| `SCAN_TOKEN` | (empty) | Lets a script ask for a scan right away (below). Empty: only admins can, from the web. |
| `TRUSTED_PROXIES` | (empty) | Your reverse proxy's addresses or ranges, comma-separated (`172.18.0.0/16, 192.168.1.10`). See [reverse-proxy.md](reverse-proxy.md). |
| `BACKUP_DIR` | (empty) | Where hourly database snapshots go (say a NAS folder). It keeps the newest 48 and the first of each of the last 30 days. |
| `WORKER_TOKEN` | (generated) | The analyzer's password for the server's `/internal` API. Leave it unset: the server makes one at first start and keeps it in `WORKER_TOKEN_FILE`, which the analyzer reads. |
| `WORKER_TOKEN_FILE` | `$DATA_DIR/worker-token` | The compose file sets `/worker/token`: a folder of its own, so the analyzer can be given the token without the database. |

## Analyzer (`pixel-radio-analyzer`)

| Variable | Default | |
|---|---|---|
| `SERVER_URL` | `http://pixel-radio:8080` | How the analyzer reaches the server. |
| `MUSIC_ROOT` | `/music` | The same music folder as the server's, read-only. |
| `DATA_DIR` | `/data` | The analysis cache (`features.sqlite`) and the model files (`models/`). |
| `PUID`, `PGID` | `1000` | Use the server's, so it can read the worker token. |
| `WORKER_TOKEN` / `WORKER_TOKEN_FILE` | `/worker/token` | The server's worker token, or the file it's in: mount the server's token folder (`./worker`) there, read-only. Don't mount the server's data folder: the analyzer has no need for the database. |
| `SCAN_NAMES` | `tags` | Where artist, album and title come from (below). |
| `ANALYZER_WORKERS` | `1` | Files analyzed at once. More is faster, if you have the cores and the memory. |
| `ANALYZER_THREADS` | `2` | Threads per file. |
| `MUSICBRAINZ_CONTACT` | (the project's URL) | Your email address or a URL. MusicBrainz asks every client to say who runs it, and it goes into the User-Agent of the artist lookups. |

## Names: tags or folders

`SCAN_NAMES=tags` (the default) names everything from the files' tags: album artist (else artist), album, date,
title, track and disc numbers, genres. Where a tag is missing, the folder and file names fill in. An album is a
folder; disc folders inside it (`CD 1`, `Disc 2`) belong to it.

`SCAN_NAMES=folders` is for a library organized by folders, like

```
Artist/
  2007 Album/01 - Title.mp3
  2012 Live Album (Live)/CD 1/01 - Title.flac
  EPs/2010 An EP/01 - Title.m4a
```

The artist is the top folder, the album and year come from the album folder (`2007 Album`, `2007 - Album`,
`[2007] Album`, `Album (2007)`), the kind (album, EP, single, live, compilation, demo) from the folder's name or the
grouping folder above it (`EPs`, `Singles`, `Live Albums`, `Compilations`, `Demos`), track numbers and titles from
the file names. Only genres come from the tags. Picture folders (`Covers`, `Scans`, `Artwork`, …) are skipped. A
bonus disc or a box set's part kept in a folder of its own inside its album (`2007 Album/2007 Album Bonus CD`) is
shown as part of that album.

Changing `SCAN_NAMES` renames things in the library but loses nothing: votes and history follow the tracks.

## Scans

The analyzer scans at start and whenever the server asks for one: every `SCAN_INTERVAL`, when an admin presses
**Scan the music folder now** (Account page, Analyzer), or when a script calls the webhook:

```bash
curl -X POST -H "Authorization: Bearer $SCAN_TOKEN" http://<host>:8080/api/scan
```

Call it at the end of whatever adds music (a download script, a tagger, a sync job). A scan reads only new and
changed files' tags, so it's cheap; new tracks are analyzed and show up a few minutes later. Files modified in the
last minute are left for a minute later, in case they're still being copied. A file that's moved or retagged keeps
its votes and history (tracks are identified by their audio, not their path or tags).

When the music folder is missing or empty (a share that didn't mount), the scan stops without touching the library,
and a library that suddenly shrinks by more than 5% isn't uploaded until someone runs `push.py --force` (inside the
analyzer container: `docker exec -it pixel-radio-analyzer python /app/push.py --force`).

## Covers and artist pictures

Album covers: `cover.jpg`, `folder.jpg` or `front.jpg` (or `.png`) in the album folder, else the picture embedded in
the first file, else a cover in the folder above a disc folder. Artist pages show a photo (`folder.jpg` or
`artist.jpg`), a backdrop (`backdrop.jpg` or `fanart.jpg`) and a logo (`logo.png`) from the artist's folder, where
there are any.

## Accounts

The first account is made in the web with the setup code from the server's log, and is an admin. Admins add, reset
and remove the others on the Account page. From the command line:

```bash
docker exec -it pixel-radio pixel-radio user add NAME [-admin]
docker exec -it pixel-radio pixel-radio user passwd NAME
docker exec -it pixel-radio pixel-radio user list
```

Sign-ins are limited per address (10 per 10 minutes) and per account name (20 per hour).
