# Intake tests

Run all of them from `intake/scripts` with `pwsh tests/Run-Tests.ps1`. They need PowerShell 7, Pester 5, ffmpeg and
TagLibSharp (`Get-TagLib.ps1`). CI runs the same command.

- `lib/*.Tests.ps1` (Pester): parsing album and track names, and the duplicate checks (song matching, release types,
  edition names, title similarity). The popularity lookups are tested with mocked requests, without network.
- `test-split-artist-album.ps1`: splitting flat `Artist - Album` folders. A known artist wins, and a year is never an
  artist. No files involved.
- `test-deezer-match.ps1`: the Deezer photo fallback only takes a photo when the Deezer artist has one of our albums.
  No network.
- `test-convert-short.ps1`: `Convert-Lossless.ps1` on a new library with a 2-second FLAC. The FLAC is converted (there
  is no minimum size) and the original goes to quarantine.
- `test-tags.ps1`: `Normalize-Tags.ps1` on a test library made with ffmpeg. A file it rewrites has no ID3v1 tag left, a
  real ID3v1 tag is removed and counted, and a second pass changes nothing.

To try the whole pipeline without touching your library, make a small library in a temp folder
(`<lib>/<Artist>/<YYYY Album>/NN - Title.mp3`; one-second files from `ffmpeg -f lavfi -i anullsrc` are enough), put
test releases in `<lib>/.intake/`, and run in one pwsh session:

```powershell
$env:MUSIC_LIBRARY = '<lib>'
./Rebuild-Catalog.ps1
./Process-Intake.ps1 -SkipArtistArtFetch
```

All scripts follow `MUSIC_LIBRARY`, so the catalog, staging and quarantine stay inside `<lib>`. The trim's moves are
listed in `<lib>/.quarantine/trim/<run>/manifest.tsv`.
