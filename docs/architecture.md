# How it works

```
music folder (read-only)
   │
   ├── analyzer ── scan ─ analyze ─ upload ──► server ── web player, apps
   │                                  ▲           │
   │       MusicBrainz, ListenBrainz, │           └── SQLite: accounts, stations, votes, history, playlists
   │       Wikipedia ─── artist graph ┘
   └──────────────────────────────────────────► server streams the files
```

## The analyzer

**Scanning.** `analyzer/scan.py` walks the music folder and names every file, from its tags or from the folder
layout ([configuration](configuration.md#names-tags-or-folders)). Tags are read once per file and cached by size and
modification time, so a scan of an unchanged library is quick. The server says when to scan (on its interval, the
webhook or an admin's request); the analyzer waits for that on `GET /internal/scan`.

**Track identity.** A track's ID is the SHA-1 of its audio, without the tags: MP3 frames without the ID3 and APE tags,
the M4A `mdat` payload, the FLAC frames after the metadata blocks, the Ogg audio packets after the header packets.
Retagging, renaming and moving keep the ID, and with it the votes and history; a re-encode is a new track. Tracks that
disappear are marked gone, never deleted, so history keeps resolving.

**Analysis.** Each new file is decoded once with ffmpeg. One decode feeds:

- **Discogs-EffNet** (the Music Technology Group's model, run under onnxruntime with a numpy port of Essentia's mel
  front end): a 1280-dimensional embedding of the sound, averaged over the track, and probabilities for 400 Discogs
  styles;
- **loudness** (EBU R128 integrated, and the peak), so the player can level tracks.

The embeddings go to the server with a PCA projection to 128 dimensions, which the server applies at load.

**The artist graph** (`analyzer/graph.py`, daily). Each artist's MusicBrainz ID, confirmed by matching albums (the
candidate whose release groups match most of the library's albums wins; unconfirmed artists are reported, never
guessed), similar artists from ListenBrainz, and for the artist pages the English Wikipedia introduction and
MusicBrainz genres. The graph links library artists to each other and to artists you don't have (the suggestions on the
Account page).

## The stations

A station is a few seed artists and a few knobs (how adventurous, how much from the seeds themselves, live tracks). Every pick is two-stage: **an artist
first, then a track**, so artists with big catalogues don't crowd the rest out.

1. **Seed or explore.** A share of picks goes to the seed artists (equally, tempered by how recently each played). The
   rest explore: artists whose best tracks sound close enough to the seeds (closer at low adventure), chosen by a
   softmax over their scores, plus a few wild cards from the artist graph.
2. **The track.** Within the artist, a softmax over its tracks' scores: sound similarity to the seeds and to the
   station's 👍 (and away from its 👎), the style profile, and fatigue for songs played in the last weeks.

Hard rules come first: cooldowns for the track, album and artist, the same song on another release counts as the same
song, banned artists, intros and interludes, live tracks per the knob.

**Votes** act at three ranges: the song itself (a 👎 song is effectively gone), its artist (a lean that grows with
votes), and tracks that sound like it. 👍👍 counts double. A song played through without a vote is a weak 👍; an early
skip is half a 👎. Votes fade with listening (not with time) down to a floor, so a station can drift with your mood but
keeps what made it. The third 👎 on an artist offers a ban.

Every account also has a light profile across all its stations, and account-wide settings on the Account page: artists
and songs banned everywhere, and artists turned up or down.

The weights live in `internal/radio/params.go`. `analyzer/station.py` is a numpy prototype of the same recommender, where
changes are tried before they're ported to Go. `pixel-radio simulate` and `pixel-radio replay` judge a change on a copy
of a real database: the first runs production picks on a simulated clock, the second scores weights against what
listeners actually voted.

## The server

Go, standard library first, SQLite (modernc, no cgo). It serves the web player (plain JavaScript modules, no build
step), streams the files with range requests, finds covers in the album folders or inside the files, and keeps the
library in memory (rebuilt when the analyzer commits an upload).

- `/api/*`: the player's and the apps' API, with session cookies or bearer tokens (each device signs in on its own and
  can be signed out from the Account page).
- `/internal/*`: the analyzer's API, with the worker token, from your network only.
- `/healthz`: version, track count, whether the music folder is mounted.

Playlists keep songs by track ID (or an artist, kept up to date), and the queue is a hidden playlist per account, so a
phone and the web share it.

## The apps

The iPhone (with CarPlay), Android (with Android Auto), Mac and Windows apps use the same `/api` as the web player.
The phones keep a cache of recent picks and their files, so a station keeps playing offline, ranked on the phone by the
same rules, and they report what they played when they're back.
