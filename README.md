# Pixel Radio server

A self-hosted radio for your own music library. You start a station from a few artists, and it plays music from your
collection, learning from 👍, 👎 and skips. Everyone in the family gets their own account and stations. The server has
a built-in web player, and the Pixel Radio apps for iPhone (with CarPlay), Android (with Android Auto), Mac and Windows
connect to it.

Website, screenshots and the apps: [pixel-radio.app](https://pixel-radio.app).

It runs as two containers next to your music: the **server** (Go, SQLite and the web player) and the **analyzer**
(Python), which scans the music folder, analyzes each track once and sends the results to the server.

## Run it

You need Docker (amd64 or arm64) and a music folder with MP3, AAC/M4A, FLAC, Ogg Vorbis or Opus files.

```bash
git clone https://github.com/potakhov/pixel-radio-server && cd pixel-radio-server
cp deploy/.env.example deploy/.env      # set MUSIC_DIR, and PUID/PGID to the user that should own the data
docker compose -f deploy/compose.yaml up -d
docker logs pixel-radio                 # shows the setup code for the first account
```

Open `http://<host>:8080`, enter the setup code and create your account. You can add the rest of the family's accounts
from the Account page. On first start the analyzer downloads its model and then works through the library. Stations
start playing as soon as the first tracks are analyzed. The first pass over a big library takes hours on a CPU; after
that, only new and changed files are analyzed.

The server finds new music at the next scan (every hour by default), when an admin clicks **Scan the music folder
now** on the Account page, or when a script calls the scan webhook. More:

- [Configuration](docs/configuration.md): all settings, naming from tags or folders, scans, backups.
- [Behind a reverse proxy](docs/reverse-proxy.md): HTTPS with Caddy, Traefik, nginx or a Cloudflare Tunnel.
- [Apps](docs/apps.md): connecting the iPhone, Android, Mac and Windows apps (get them at
  [pixel-radio.app](https://pixel-radio.app)).
- [How it works](docs/architecture.md): the analysis, the stations, the votes.

## Adding music with the intake (optional)

The server plays whatever is in the music folder. The **intake** is an optional third container that puts music there
for you. You drop downloads into an inbox folder, and the intake fixes folder and track names, converts lossless files
to MP3, adds tags and covers, and removes duplicates. Then it moves each finished album into the library and tells the
server to scan. Claude Code handles the cases the scripts can't, like odd folder names, a misspelled artist or a
missing cover. It can ask you on Telegram, or decide by itself. Without Claude, the scripts alone handle albums with
clean names.

It can also organize an existing collection: feed your old, unsorted folders through the inbox in batches, and they
come out sorted into a new library.

```bash
# in deploy/.env: INTAKE_DIR, ANTHROPIC_API_KEY (or CLAUDE_CODE_OAUTH_TOKEN), SCAN_TOKEN
docker compose -f deploy/compose.yaml --profile intake up -d
```

A run starts when new music has settled in the inbox, when a download client calls it over HTTP, or when you run
`docker exec pixel-radio-intake intake trigger`. Setup, Telegram and all settings are in
[intake/README.md](intake/README.md).

## What's inside

- `cmd/`, `internal/`: the server and the web player (Go, SQLite, no JavaScript build step).
- `analyzer/`: the scanner, the audio analysis (Discogs-EffNet embeddings with onnxruntime) and the artist graph from
  MusicBrainz, ListenBrainz and Wikipedia (Python).
- `intake/`: the optional music intake (a PowerShell pipeline, a Claude Code skill and a Python runner).
- `deploy/`: Docker Compose for all three.
- `art/`: Pixel, the cat in headphones, and the script that makes every icon from the artwork.

## License

The code is MIT (`LICENSE`). These are not covered by it:

- **The name "Pixel Radio" and the Pixel artwork** (`art/` and the images made from it): all rights reserved. A fork
  that publishes apps or a hosted service must use its own name and artwork.
- **The analyzer's model**, EffNet-Discogs by the Music Technology Group (Universitat Pompeu Fabra, Essentia), is
  licensed CC BY-NC-SA 4.0, free for non-commercial use. Commercial use needs a license from MTG or a different model.
- **Artist biographies** come from Wikipedia under CC BY-SA and are credited where they appear.
- **The intake image** includes TagLibSharp (LGPL-2.1), unmodified. Claude Code is not included; the intake installs
  it from Anthropic on first start, and Anthropic's terms apply to its use.
