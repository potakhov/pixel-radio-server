---
name: process-intake
description: Use when new music is waiting to be added to the music library - dropped into the library's .intake folder, or handed over as a batch folder by the unattended intake runner. Normalizes folder names to "YYYY Album Name (Edition)" and tracks to "NN - Title.ext", standardizes cover.jpg, converts FLAC/ALAC to MP3, normalizes ID3 tags (album artist, album, year, track, embedded cover), trims duplicates, publishes each finished album into the library with one rename, and updates the catalog. Trigger phrases include "process intake", "intake the new music", "I added new albums".
---

# Process the music intake

Take new music from an intake folder, run the normalization pipeline on a staged copy, and publish each finished album into the library. The library is a folder of `<Artist>/<YYYY Album>/NN - Title.mp3`, which Pixel Radio scans and plays.

## Where things live

| | |
|---|---|
| Library | `MUSIC_LIBRARY` (`/music` in the container) |
| Manual intake | `<library>/.intake/` (`MUSIC_INTAKE`), or any folder passed with `-IntakePath` |
| Staging | `<library>/.staging/<run>/` |
| Quarantine | `<library>/.quarantine/` |
| Catalog and reports | `<library>/.catalog/` (`INTAKE_CATALOG`): `tracks.csv`, `summary.md`, `reports/` |
| Scripts | `intake/scripts/` of the repository (`/app/scripts` in the container; the unattended prompt names it) |

**Dot-folders are invisible to the library.** Every walk skips them (`Test-IsSystemFolder` in `lib/Common.ps1`), and so does the server's scanner, so they never reach the catalog or the radio. That is why intake, staging, quarantine and the catalog are dot-folders. Never create working folders in the library without a leading dot.

## How the pipeline works

`Process-Intake.ps1`:

1. **Stage.** Every album leaf moves from the intake folder to `.staging/<run>/<Artist>/<YYYY Album>`. Artist names are matched to existing library folders case-insensitively, and the library's spelling wins. Anything that would collide with an existing album stays in intake.
2. **Trim** (`Trim-Intake.ps1`, right after the track renaming; `-NoTrim` skips it). It keeps the library free of duplicates:
   - **Live albums** go.
   - **Another edition of an album already in the library**: the most complete edition stays. Completeness means most songs, then most studio songs, then not a vinyl rip, and on a tie the one already in the library.
     - A new edition with nothing new goes.
     - A new edition that has every song of an old one **supersedes** it.
   - **Compilations, splits, demos and promos** go when every song is on a kept album.
   - **Singles and EPs** go when every song is on an album. Otherwise:
     - a release from this year or last stays, because its album usually follows and then supersedes it;
     - an older one stays only if its best song has ≥2 % of the artist's ListenBrainz listeners (`lib/Popularity.ps1`; one that can't be ranked stays).
   - **A library single, EP, compilation or demo whose songs are now all on a new album** is superseded by it.

   Songs match on title, ignoring remaster/bonus/edit tags but not live/demo/instrumental/acoustic/remix. A near-identical title also counts if the lengths are within 3 s. Errors lean toward keeping.

   Staged releases that go are moved to `.quarantine/trim/<run>/` at once. Superseded library releases are moved there by `Publish-Staged.ps1`, only after what replaces them is published (the list waits in `<run>/.trim-plan.json`). Every move is logged in `manifest.tsv` there, and the report is `reports/trim-<run>.md`. To undo, move the folder back and run the catalog update.
3. **Process in staging.** These steps run with `MUSIC_ROOT` pointed at the staging run, so they touch only the new albums:
   - `Rename-Tracks.ps1`: track file names.
   - `Normalize-AlbumArt.ps1`: `cover.jpg`.
   - `Extract-EmbeddedArt.ps1`: a cover from the tags when the folder has none.
   - `Convert-Lossless.ps1`: FLAC/ALAC → MP3 V0; originals go to `.quarantine/replaced-lossless/`.
   - `Get-ArtistArtwork.ps1`: artist pictures, for **new** artists only.
   - `Normalize-Tags.ps1`: ID3 tags, repeated per artist until a pass changes nothing (usually 2 passes).
4. **Publish** (`Publish-Staged.ps1`, unless `-NoPublish`). Each album is **renamed** into `<library>/<Artist>/`, or a new artist's whole folder into `<library>/`. Staging is inside the library, so this is one atomic rename per album, and the library only ever sees a finished album appear. An album still holding `.flac` or `.tmp` files (a failed conversion), or whose destination exists, stays in staging and is reported.
5. **Update the catalog** (`tracks.csv`) incrementally.

Reports: `reports/intake-<run>.md` and `intake-<run>.json`, plus one report per step.

## Expected intake layout

```
<intake>/
├── <Artist Name>/
│   └── <album folder>/
│       ├── <track files...>
│       └── [optional artwork: cover.jpg, folder.jpg, etc.]
└── <Artist Name> - <album folder>/      ← flat drop, also accepted
    └── <track files...>
```

- **Flat `Artist - Album` folders** (audio or `CD N` discs directly inside, no artist wrapper) are split by `Split-ArtistAlbumFolder` (`lib/Parsers.ps1`):
  - An existing artist that prefixes the name wins, longest match first and case-insensitively, and the library's spelling is used.
  - Otherwise the name splits on the first ` - ` (en and em dashes also count).
  - The dry run prints a `flat album folder: … -> artist '…'` line for each one.
  - A folder with no artist to split off (`2026 - Name`, `Name (2026)`) is reported as `UNRESOLVED` and left in intake.
- An artist folder that matches no existing artist creates a new artist, and `Get-ArtistArtwork.ps1` fetches its pictures from TheAudioDB. A photo TheAudioDB lacks comes from Deezer, taken only when the Deezer artist has one of our albums (`lib/Deezer.ps1`); Deezer has no backdrops or logos. Names TheAudioDB knows under another spelling go in `<catalog>/artist-aliases.json`.
- Album folder names can be in any format the parser knows; it normalizes them to `YYYY Album Name (Edition)`.
- Multi-disc layouts (`CD 1/`, `CD 2/`, `Disc 1/`, `Диск 1/`) are supported.
- Top-level dot-folders inside the intake folder (e.g. `.held`) are ignored.

## Running the scripts

**Always use `pwsh` (PowerShell 7), never Windows PowerShell 5.1** (`powershell.exe`):

```bash
pwsh -NoProfile -File <scripts>/Process-Intake.ps1 -DryRun
pwsh -NoProfile -File <scripts>/Process-Intake.ps1 -NoPublish
pwsh -NoProfile -File <scripts>/Publish-Staged.ps1 -RunPath <library>/.staging/<run>
```

The scripts find the library from `MUSIC_LIBRARY`, which the unattended runner sets.

> **Why `pwsh` matters.** The scripts are UTF-8 with no BOM and contain em dashes and Cyrillic names. 5.1 reads BOM-less files as ANSI and mis-parses them, and its .NET Framework runtime cannot load TagLibSharp. `lib/Common.ps1` refuses to start under 5.1.

### Flags (`Process-Intake.ps1`)

- `-DryRun`: preview the staging step and exit.
- `-NoPublish`: run every step but leave the albums in `.staging/<run>/` for inspection; publish with `Publish-Staged.ps1 -RunPath`. **Prefer this**: problems found in staging cost nothing, while problems found after publishing are already in the library (and the radio analyzes new albums soon after).
- `-IntakePath <folder>`: take music from somewhere other than `.intake`.
- `-NoTrim`: publish everything and supersede nothing.
- `-SkipConversion`, `-SkipArtistArtFetch`, `-SkipReCatalog`
- `-FullReCatalog`: re-read tags for every file instead of reusing the cache. Rarely needed; `Rebuild-Catalog.ps1` does the same for changes made outside the pipeline.

## Procedure

1. **List the intake folder.** If it is empty, say so and stop.
2. **Run `-DryRun` and read the proposed destinations.** Problems are cheap to fix in intake and expensive afterwards. Look for:

   - **A destination that lost its album name or year** (e.g. `-> Artist/CD1`). The album leaf was mis-detected and its disc folders got promoted to standalone albums. Cause: a subfolder that is neither a `CD N` disc nor in `$script:PreservedSubfolders` (`lib/Common.ps1`), in an album with no audio at its own root. Find them with `find . -mindepth 2 -type d`.
   - **A destination identical to its source** (e.g. `2002.Name -> Artist/2002.Name`). The folder matched no parser rule, so it would be staged verbatim with a null year. Rename it to `YYYY - Name` in intake first.
   - **A flat folder split at the wrong dash**: a `flat album folder` line marked `(not in library)` whose artist looks wrong, e.g. a new artist whose own name contains ` - `. Nest the folder as `<intake>/<Artist>/<Album>/`. An `UNRESOLVED` line needs the same fix.
   - **A `NEW ARTIST` that is really `Artist - Album`**: a flat folder whose audio sits in a non-disc subfolder (`Artist - Album/Album/*.mp3`) is not an album leaf at the top level, so it is still read as an artist. Restructure it first.
   - **A `NEW ARTIST` that is a spelling variant of an existing one** (`Dark Tranquility` vs `Dark Tranquillity`, `Band (SWE)`). Rename it to the existing spelling.
   - **Single-file FLAC + CUE rips**: see below. Check with:

     ```bash
     find . -iname "*.cue" -printf "%h\n" | sort -u | while read -r d; do
       n=$(find "$d" -maxdepth 1 -iname "*.flac" | wc -l); [ "$n" -le 1 ] && echo "IMAGE: $d"; done
     ```

     A `.cue` beside per-track FLACs is a harmless leftover sheet; only a lone large FLAC is the dangerous case.
3. **Run with `-NoPublish`.** Capture the *whole* log, not just the tail: failures in one step surface in the middle.
4. **Check the staged albums before publishing.** The steps can all "succeed" while leaving work undone. Read the counters and account for every non-zero one:

   ```bash
   grep -nEi "skipped|missing|failed|failures|collision|no parser|unparsed|HELD|WARNING" <run log>
   ```

   - `Rename-Tracks` → `Skipped=N`: tracks whose number/title could not be parsed. They keep their original file names; `reports/rename-tracks.md` names them.
   - `Normalize-AlbumArt` → `missing=N` albums have no `cover.jpg`.
   - `Extract-EmbeddedArt` → `failed=N` had no embedded art to fall back on either. Those albums need artwork from elsewhere: put a `cover.jpg` in the staged album and re-run `Normalize-Tags.ps1` for that artist (see "Re-running steps on a staging run").
   - `Convert-Lossless` → `failures=N`: that album will be held at publish.
   - `intake-<run>.md` → "Tag passes" table: `Converged=False`, `Errors`, `Albums w/o cover` and `Unparsed year` must all be accounted for.
   - New artists: `reports/artist-artwork.md` says whether `folder.jpg`/`backdrop.jpg`/`logo.jpg` were found. When TheAudioDB and Deezer both miss the photo, find a `folder.jpg` elsewhere (MusicBrainz, Wikidata/Wikimedia Commons, the band's site) and drop it into `.staging/<run>/<Artist>/`.

   Spot-check a staged album for `cover.jpg` (not `Folder.jpg`), no `Covers/` subfolder, and correct tags.

   **Do not verify tags with `ffprobe`.** Many files carry ID3v2.3 with the *unsynchronisation* flag set, and ffprobe mis-parses them: it reports album/artist/track as absent and truncates titles on files whose tags are in fact correct. Read tags with the library the pipeline writes them with:

   ```bash
   pwsh -NoProfile -Command ". '<scripts>/lib/Common.ps1'; Import-TagLib
   \$t=[TagLib.File]::Create('<file>')
   \$t.Tag.Album; \$t.Tag.Year; \$t.Tag.Track; \$t.Tag.AlbumArtists -join ','"
   ```

5. **Publish** with `Publish-Staged.ps1 -RunPath <run>`. It updates the catalog at the end. Anything it holds back is reported with a reason.
6. **Report** what was published, what is new, and anything that needs attention.

### Re-running steps on a staging run

If a step failed, or you fixed something in staging, re-run the steps against the staging run, not the library. Do **not** re-run `Process-Intake.ps1`: the intake is empty by then, so it would exit at "nothing to do". The steps are idempotent:

```bash
MUSIC_ROOT=<library>/.staging/<run> pwsh -NoProfile -Command "
& '<scripts>/Rename-Tracks.ps1'
& '<scripts>/Normalize-AlbumArt.ps1'
& '<scripts>/Extract-EmbeddedArt.ps1'
& '<scripts>/Convert-Lossless.ps1'
& '<scripts>/Normalize-Tags.ps1' -Artist '<Artist>'   # repeat until Changed=0
"
```

Then publish with `Publish-Staged.ps1`.

### Single-file FLAC + CUE rips

An album folder that holds one large `.flac` plus a `.cue` is a full-disc image. `Convert-Lossless.ps1` maps one file to one MP3, so the album would become a single hour-long track with the CUE's track list discarded. Split it before running the pipeline:

1. Split on the CUE boundaries (`ffmpeg -ss/-to` per `INDEX 01`; frames are 1/75 s).
2. Verify the split durations sum to the source.
3. Move the image and cue to `.quarantine/cue-images/`.
4. Run the pipeline normally.

Sanitize `:` and `/` out of track titles for file names, but keep the true title in the tag. When working with someone, ask before splitting; unattended, see below.

### Known reporting quirks

- `reports/tags.md` only ever describes the last artist: `Normalize-Tags.ps1` rewrites it on every call. Process-Intake reads it after each call and puts the per-artist results in the "Tag passes" table of `intake-<run>.md`.
- `Convert-Lossless.ps1` may print `Resuming: N files already processed`. That is conversion state carried over from an earlier interrupted run, not an error.

## Unattended mode

This section applies when the prompt says **UNATTENDED**. The intake runner started you because new music arrived. Nobody is at the terminal. The prompt gives you:

- the **intake batch folder**: this run's items, moved out of the inbox;
- the **hand-off folder**, where the owner looks for anything you could not finish;
- the library and scripts paths and the run id;
- the **question policy**: whether you can ask the owner, and what to do when nobody answers.

**Talking to the owner.** `AskUserQuestion` is unavailable. When Telegram is set up you have the `intake-telegram` MCP tools:

- `ask_user`: a question with short options, optionally with images. It blocks until the owner answers or the wait times out.
- `send_photo`
- `notify`: use sparingly. Your **final message is sent to the owner as the run summary**, so don't also notify it.

If `ask_user` returns `NO REPLY CHANNEL` or `NO ANSWER`, the question is unanswered: follow the prompt's question policy. When the prompt says nobody can be asked, there are no such tools; don't look for them.

**Goal:** get every album that can be handled confidently into the library without waiting on anyone, and hand everything else off with a clear reason.

1. **Survey the batch.** Each top-level item is one download: a flat `Artist - Album (Year) [FLAC]` folder, an artist folder, a whole discography, or a single file wrapped in a folder. Downloads often carry junk: `.nfo`, `.log`, `.m3u`, `.sfv`, `.txt`, `.url`, and scan folders with odd names. Look at the tags (TagLib, as above), the folder names, `.cue`/`.log` files, and MusicBrainz (`https://musicbrainz.org/ws/2/…?fmt=json`, at most 1 request a second, with a `User-Agent` naming the intake) when you need facts such as the release year or the artist's canonical spelling.
2. **Fix the layout in the batch** until the dry run (`-IntakePath <batch> -DryRun`) is clean by the checklist in Procedure step 2:
   - Rename to `YYYY - Name`.
   - Nest under `<Artist>/`.
   - Split a discography into one folder per album.
   - Move non-audio junk out of album folders into `<batch>/.junk/`, which is never published (the runner quarantines it).
   - Spell an artist exactly like the existing library folder.

   Decide for yourself when the evidence is clear. Being wrong is cheap to fix later; asking blocks the run.
3. **Set aside what needs a decision**, by moving it to `<batch>/.held/<item>`. That means real ambiguity only:
   - two plausible artists or releases
   - a CUE image
   - a various-artists release. A single artist's compilation is not held just for being one: the trim quarantines it when all its songs are on kept albums, and publishes it when it has songs found nowhere else.
   - a bootleg, or something that may not belong in the collection
   - anything you cannot identify

   Write down the question for each held item, with what you would do by default.
4. **Process the rest:** `Process-Intake.ps1 -IntakePath <batch> -NoPublish`, then Procedure step 4 against the staging run. Fix what you can in staging:
   - Find a missing `cover.jpg` (the Cover Art Archive front cover of the matching MusicBrainz release, 500–1200 px) and re-run `Normalize-Tags.ps1` for that artist.
   - Find a new artist's `folder.jpg` if TheAudioDB and Deezer had none.
   - Retry a failed conversion.
5. **Publish** with `Publish-Staged.ps1 -RunPath <run>`. Anything it holds back that you cannot fix goes to the hand-off folder as `<hand-off>/<Artist>/<Album>/`. Leave nothing in `.staging`.
6. **Resolve the held items**, one at a time.
   - **If you can ask:** one `ask_user` per item. Say what the item is and what you would do by default, and give options. For artwork choices, attach the candidates as images. If the owner answers, apply the answer.
   - **If nobody answers, or nobody can be asked,** follow the prompt's policy:
     - **Decide:** apply your default, as below, and say in the summary what you decided and why.
     - **Hand off:** leave the item in `.held/`.
   - Once decided, move the item from `.held/` back into the batch and repeat steps 4–5 for it. Anything still in `.held/` or the batch when you finish is moved to the hand-off folder by the runner.

   **Defaults when deciding alone.** Keep the library's quality, and when unsure, prefer the reversible choice:
   - Two plausible artists or releases: take the one MusicBrainz supports with the most evidence (track count and lengths, year, label). If nothing tells them apart, hand it off.
   - A CUE image: split it as described above, but only when the CUE's track count matches and the durations sum to the source; otherwise hand it off.
   - A various-artists release: hand it off. It has no artist folder to go in.
   - A bootleg or something that may not belong: publish it if it is clearly music by an artist in the library or a real release on MusicBrainz; the trim still applies. Otherwise hand it off.
   - Anything you cannot identify: hand it off.
   - Artwork choices: the Cover Art Archive front cover of the matching release, else the largest clean candidate.
7. **Never:**
   - Delete audio. Superseded files go to `.quarantine`.
   - Overwrite or merge into an existing album.
   - Modify albums outside this run, apart from adding missing artwork to an artist you just created. The trim's supersedes, which `Publish-Staged.ps1` moves, are the pipeline's own and fine.
   - Run with `-NoTrim`, or move trimmed releases back, unless the owner asks.
   - Edit the scripts or this skill.
   - Run `Rebuild-Catalog.ps1`.
   - Touch anything outside the batch, the hand-off folder and the library.
8. **Final message = the summary.** Plain text, no Markdown tables, under ~2500 characters. Shape:

   ```
   ✅ Intake: 3 albums added (1 new artist)
   • Some Band — 2026 New Album [FLAC→MP3]
   • New Band — 2025 First Album (new artist, folder.jpg from Wikimedia Commons)
   🤔 Decided:
   • Some Band — 1999 Demo (CUE image): split into 9 tracks, durations matched
   ⚠️ Needs you:
   • Various – Hits 2026 → hand-off: various artists (asked, no answer)
   ```

   List what the trim quarantined and superseded (`trimmed` and `superseded` in `intake-<run>.json`) under `🗑 Trimmed:`, one line each with the reason, so the owner can ask for anything back.

   Lead with ⚠️ instead of ✅ when nothing was added or something failed. Mention every question you asked or decided alone, and the outcome. The runner adds the hand-off list, the cost and the run id.

## Reference

- Orchestration: `Process-Intake.ps1`, `Publish-Staged.ps1`; trim: `Trim-Intake.ps1` with `lib/Trim.ps1` and `lib/Popularity.ps1`
- Steps: `Rename-Tracks.ps1`, `Normalize-AlbumArt.ps1`, `Extract-EmbeddedArt.ps1`, `Convert-Lossless.ps1`, `Get-ArtistArtwork.ps1`, `Normalize-Tags.ps1`; shared helpers: `lib/Common.ps1`, `lib/Parsers.ps1`
- Catalog: `Build-Catalog.ps1`, `Update-Catalog.ps1`; `Rebuild-Catalog.ps1` re-reads the whole library after changes made outside the pipeline
- Tests: `tests/` (README there; `pwsh tests/Run-Tests.ps1` runs them all)
