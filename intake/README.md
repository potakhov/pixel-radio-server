# The music intake

The intake is an optional extra container for the Pixel Radio server. You put music in an inbox folder, and the intake
cleans it up and moves it into your library. It works on new downloads, and it can also sort out an existing collection
(see [Organizing an existing library](#organizing-an-existing-library)).

What it does to each album:

- Moves it to `<Artist>/<YYYY Album (Edition)>/NN - Title.mp3`. It understands flat `Artist - Album (2024) [FLAC]`
  folders, whole discographies and multi-disc sets, and it spells an artist the way your library already does.
- Converts FLAC and ALAC to MP3 V0.
- Adds a `cover.jpg`, and a photo for a new artist.
- Sets the tags: album artist, album, year, track and disc numbers, and the embedded cover.
- Removes duplicates. Live albums are dropped, and so are singles, EPs and compilations whose songs are already on an
  album. A new edition that adds nothing is dropped, and one that has everything an older edition has replaces it.
  Nothing is deleted: removed files go to `.quarantine/` in the library, with a log.
- Prepares the album in a staging folder inside the library and moves it in with a single rename, so the server never
  sees half an album.

A PowerShell pipeline (`scripts/`) does the work. [Claude Code](https://code.claude.com) runs it, following the
`process-intake` skill (`skill/`), and handles what the pipeline can't: odd folder names, a misspelled artist, a missing
cover (it looks on the Cover Art Archive), or a CUE image that needs splitting. It checks the result before anything
goes into the library. When it isn't sure, it can ask you on Telegram. With no Telegram, or no answer, it decides by
itself or leaves the item for you.

You can also run the pipeline without Claude (`INTAKE_AGENT=none`). It then adds the albums it can read and leaves the
rest for you.

## Run it

The intake is a third service in `deploy/compose.yaml`. It only starts when you ask for its profile:

```bash
# in deploy/.env: INTAKE_DIR, ANTHROPIC_API_KEY (or CLAUDE_CODE_OAUTH_TOKEN), SCAN_TOKEN, and SCAN_NAMES=folders
docker compose -f deploy/compose.yaml --profile intake up -d
docker logs -f pixel-radio-intake
```

- `INTAKE_DIR` is the inbox: your download client's "completed" folder, or any folder you copy albums into.
- The intake mounts the library read-write; the server and the analyzer keep it read-only. It runs as `PUID:PGID`, so
  that user needs write access to the music folder.
- Claude Code is not in the image. On first start the container installs it into its data folder
  (`deploy/intake-data/home`) with Anthropic's installer, and it checks for updates on every start.
  `CLAUDE_CODE_VERSION` can pin a version. You need your own credentials, one of:
  - an [Anthropic API key](https://console.anthropic.com) (`ANTHROPIC_API_KEY`), paid per use. `INTAKE_BUDGET_USD`
    limits what one run can spend, and every summary says what the run cost.
  - a token for your own Claude subscription (`CLAUDE_CODE_OAUTH_TOKEN`, made with `claude setup-token`), for your own
    use.
- Set the same `SCAN_TOKEN` for the server and the intake. After each run the intake calls the server's scan webhook,
  so new albums are playable within minutes instead of after the next scheduled scan.
- `SCAN_NAMES=folders` is a good fit: the intake keeps folder names clean, so the server can name everything from them
  (see [configuration](../docs/configuration.md)).

You can start with empty folders. On start the intake creates the inbox, the `.handoff` and `.runs` folders inside it,
and its own data folders. If Docker created a missing mount folder (owned by root), the intake takes it over as long as
it is empty. It then builds the library's catalog (`<library>/.catalog/tracks.csv`), which it uses to find duplicates
and existing spellings. On a big library this takes a while, once.

The log says how many artist folders it found, so a wrong `MUSIC_DIR` shows up as "0 artist folder(s)". Once a library
has had a catalog, the intake won't run if the catalog disappears, because that usually means the library isn't mounted.

## Starting a run

A run takes everything waiting in the inbox, sorts it into the library and sends a summary. Only one run happens at a
time; music that arrives during a run waits for the next one. There are three ways to start a run, and you can use
any of them together.

### Watching the inbox

With `INTAKE_WATCH=true` (the default in the compose file), the intake checks the inbox every minute. It takes an item
once nothing in it has changed for 10 minutes (`INTAKE_SETTLE_MINUTES`) and it has no partial downloads (`*.part`,
`*.!qB`, `*.crdownload`). This works for copying albums by hand and for most download clients.

### HTTP

Set `INTAKE_TRIGGER_TOKEN` to a long random string (`openssl rand -hex 32`) and publish port 8090 (uncomment `ports:` in
the compose file, and keep it on your LAN). A download client can then start a run when a download finishes:

```bash
curl -fsS -X POST -H "Authorization: Bearer $INTAKE_TRIGGER_TOKEN" http://intake-host:8090/run
# or only some items, by their names in the inbox:
curl -fsS -X POST -H "Authorization: Bearer $INTAKE_TRIGGER_TOKEN" -H "Content-Type: application/json" \
     -d '{"items": ["Some Band - Some Album (2024) [FLAC]"]}' http://intake-host:8090/run
```

The call returns `202` right away and the run starts after it. `GET /status` (same token) shows what the intake is
doing; `GET /healthz` needs no token. A triggered run doesn't wait for files to settle, so move the finished download
into the inbox before you call it.

### From the host

No port needed:

```bash
docker exec pixel-radio-intake intake trigger              # everything in the inbox
docker exec pixel-radio-intake intake trigger "Some Album"  # only these items
docker exec pixel-radio-intake intake status
```

With `INTAKE_WATCH=false` and no triggers, nothing runs.

The intake ignores inbox names that start with `.` or `_`, so `_later/` is a place to park things. Each run works in
`<inbox>/.runs/<run>/`. If the container stops during a run, its items go back to the inbox on the next start and run
again.

## After a run

- Finished albums are in the library, and the catalog is updated.
- What the intake couldn't finish is in the hand-off folder (`INTAKE_HANDOFF`, by default `<inbox>/.handoff`), and the
  summary says why. Typical reasons: an unclear release nobody answered about, a various-artists compilation, or
  something it couldn't identify. Fix it and move it back into the inbox, or run the pipeline on it yourself.
- Download leftovers (`.nfo`, `.sfv`, `.m3u` and the like) are in `<library>/.quarantine/intake-junk/<run>/`.
- Replaced files are in `<library>/.quarantine/`: lossless originals after conversion, removed duplicates and old
  artwork. Each folder has a `manifest.tsv` listing the moves. Empty it when you're happy with the result.
- The summary goes to Telegram (if set up), the container log and `intake-data/logs/<run>.summary.txt`. Claude's full
  transcript is next to it.
- Each step writes a report to `<library>/.catalog/reports/`.

The intake's folders in the library (`.catalog`, `.staging`, `.quarantine`) start with a dot, and both the server and
the pipeline skip dot-folders.

## Organizing an existing library

The intake can also turn an unsorted or badly sorted collection into an organized library. Point `MUSIC_DIR` at a new,
empty folder, which becomes the organized library, and feed the old collection to the intake through the inbox a little
at a time:

1. Start the intake with the empty library. It builds an empty catalog.
2. Copy a few artists or a few dozen albums from the old collection into the inbox. If you have no room for a copy,
   move them, but keep a backup until you've checked the result. With watching on, each batch starts once the copy has
   settled.
3. Read the summary and check the new library. Then do the next batch.

Some tips:

- Keep batches small. Each run is limited by `INTAKE_BUDGET_USD` and `INTAKE_MAX_HOURS`, and a small batch is quicker
  to check.
- To save money, do a first pass with `INTAKE_AGENT=none`. The pipeline alone adds every album with readable names
  and tags, and hands off the rest. Then switch to `INTAKE_AGENT=claude` and move the hand-off folder's contents back
  into the inbox.
- Duplicate removal applies here too: live albums, repeated editions and singles already on an album end up in
  `.quarantine/`, not in the new library. To keep everything, run with `INTAKE_AGENT=none` and
  `INTAKE_PIPELINE_FLAGS=-NoTrim`.
- The server and the analyzer use the same `MUSIC_DIR`, so you can listen to the new library while it fills up.

## Telegram (optional)

Create a bot with [@BotFather](https://t.me/BotFather), send it a message, and set:

```
TELEGRAM_BOT_TOKEN=123456:ABC...
TELEGRAM_CHAT_ID=<your chat id>   # from https://api.telegram.org/bot<token>/getUpdates after you messaged the bot
```

The intake sends a message when a run starts and the summary when it ends. During a run, Claude can ask you about an
unclear item. The question has buttons, or you can reply in your own words, and it may include artwork to choose from.
Questions come at the end of a run, after everything else is in the library, so only that item waits for you. A
question waits up to 12 hours (`INTAKE_ASK_TIMEOUT_MIN`).

The intake reads answers by polling the bot (`getUpdates`), so use a bot just for the intake: no webhook, and no other
program reading its updates.

When nobody answers, or Telegram isn't set up, `INTAKE_UNANSWERED` decides what happens:

- `decide` (the default): Claude goes with its best choice. For example, it splits a CUE image if the track list
  matches, picks the release MusicBrainz best supports, or adds a bootleg by an artist you already have. The summary
  lists every such decision. Releases it can't identify and various-artists releases still go to the hand-off folder.
- `handoff`: anything that needed a question goes to the hand-off folder.

If your bot already has a webhook, set `TELEGRAM_REPLY_RELAY_URL` and `TELEGRAM_REPLY_RELAY_TOKEN` instead. They point
at your own service, which receives the bot's updates and holds the intake's questions:

- `POST {url}/questions` with `{"text", "options"}` returns `{"id"}`.
- `GET {url}/questions/{id}?wait=50` waits for `{"status": "pending"|"answered"|"expired", "answer"}`.

Both requests send `Authorization: Bearer {token}`. The intake still sends its own messages with the bot token.

## Settings

All of these are environment variables of the `intake` service.

| Setting | Default | |
|---|---|---|
| `ANTHROPIC_API_KEY` / `CLAUDE_CODE_OAUTH_TOKEN` | | Claude Code's credentials (one of the two). |
| `INTAKE_AGENT` | `claude` | `none` runs the pipeline alone, without AI. |
| `INTAKE_PIPELINE_FLAGS` | | Extra flags for `Process-Intake.ps1` when `INTAKE_AGENT=none`: `-NoTrim`, `-SkipConversion`, `-SkipArtistArtFetch`. |
| `CLAUDE_CODE_VERSION` | `stable` | `stable`, `latest`, or a version number. |
| `INTAKE_MODEL` | Claude Code's default | The model, such as `sonnet` or `opus`. |
| `INTAKE_BUDGET_USD` | `5` | The most one run can spend. |
| `INTAKE_MAX_HOURS` | `12` | A run is stopped after this long. |
| `INTAKE_WATCH` | `false` (`true` in the compose file) | Watch the inbox. |
| `INTAKE_SETTLE_MINUTES` | `10` | How long an item must stay unchanged before it's taken. |
| `INTAKE_POLL_SECONDS` | `60` | How often the inbox is checked. |
| `INTAKE_TRIGGER_TOKEN` | | Turns on the HTTP trigger. |
| `INTAKE_PORT` | `8090` | The HTTP trigger's port. |
| `INTAKE_UNANSWERED` | `decide` | `decide` or `handoff` (see Telegram). |
| `INTAKE_ASK_TIMEOUT_MIN` | `720` | How long a Telegram question waits. |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | | Telegram. |
| `TELEGRAM_REPLY_RELAY_URL`, `TELEGRAM_REPLY_RELAY_TOKEN` | | Answers through your own relay. |
| `SCAN_URL`, `SCAN_TOKEN` | | The server's scan webhook, called after each run. |
| `MUSICBRAINZ_CONTACT` | | Your email or URL, sent with MusicBrainz lookups. |
| `INTAKE_HANDOFF` | `<inbox>/.handoff` | Where unfinished items go. |
| `INTAKE_CATALOG` | `<library>/.catalog` | The catalog and the reports. |
| `INTAKE_CATALOG_PREFIX` | | Added before every path in `tracks.csv`, such as `X:\` to share the catalog with a Windows machine that has the library on `X:`. |
| `INTAKE_UMASK` | `002` | New files are group-writable. |
| `INTAKE_LOG_DAYS` | `90` | Logs older than this are deleted. |
| `TRIM_MIN_SHARE`, `TRIM_RECENT_YEARS` | `0.02`, `1` | An older single or EP is kept only if its best song has at least this share of the artist's listeners. Singles and EPs from this year or last (`1`) are always kept. |
| `PUID`, `PGID` | `1000` | The user the intake runs as. |

If TheAudioDB knows an artist under another spelling, such as a transliteration, list it in
`<catalog>/artist-aliases.json`: `{ "Folder Name": ["Other Spelling"] }`.

## Without Docker

The scripts run anywhere PowerShell 7 runs (Windows, macOS, Linux), with ffmpeg on the PATH:

```powershell
cd intake/scripts
./Get-TagLib.ps1                      # once: downloads TagLibSharp from NuGet into lib/
$env:MUSIC_LIBRARY = 'D:\Music'       # the other paths follow from it
./Rebuild-Catalog.ps1                 # once
./Process-Intake.ps1 -DryRun          # reads <library>/.intake, or -IntakePath <folder>
./Process-Intake.ps1 -NoPublish       # then ./Publish-Staged.ps1 -RunPath <library>/.staging/<run>
```

To work through it with Claude Code yourself, link the skill into your skills folder (on Windows, copy it):
`ln -s "$PWD/intake/skill/process-intake" ~/.claude/skills/process-intake`. Then ask Claude to "process the intake".

The runner also works without Docker on Linux or macOS (Python 3.11 or newer): `python3 intake/runner/intake.py serve`.
It needs the settings above, plus `INTAKE_DATA`, `INTAKE_INBOX`, `MUSIC_LIBRARY` and an installed `claude`.

## Tests

```bash
cd intake/scripts && pwsh tests/Run-Tests.ps1        # needs Pester 5, ffmpeg and TagLibSharp
cd intake/runner && python3 -m unittest -v test_intake
```

## Licenses

The intake is MIT, like the rest of the repository. The image includes TagLibSharp (LGPL-2.1,
https://github.com/mono/taglib-sharp), PowerShell (MIT) and ffmpeg (LGPL/GPL, from Debian), unmodified. Claude Code is
not included. The intake installs it from Anthropic on first start, and Anthropic's terms apply to its use.
