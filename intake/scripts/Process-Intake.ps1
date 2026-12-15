# Process-Intake.ps1: take new music from the intake folder into the library.
#
# Stages every album leaf from the intake folder, runs the normalization steps
# on the staged copies (track names, the trim, album art, embedded art, lossless
# conversion, artist art, tags), then publishes each finished album into the
# library with a single rename and updates the catalog.
#
# Why stage: the library is live (Pixel Radio plays from it, and other machines
# may browse it). The steps run under .staging/<run>/ - a dot-folder, which every
# walk skips - and an album enters the library only once it is finished. Staging
# is inside the library, on the same filesystem, so publishing is a rename, never
# a copy.
#
# Intake layout (MUSIC_INTAKE, <library>/.intake by default, or -IntakePath):
#   <intake>/
#   ├── <Artist Name>/
#   │   └── <album folder>/
#   │       ├── <track files...>
#   │       └── [optional artwork]
#   └── <Artist> - <album folder>/     (flat: audio or CD N discs directly inside;
#       └── <track files...>           the artist is split off the folder name)
#
# Artist folder names are matched to existing artists case-insensitively (the
# live spelling wins); anything else becomes a new artist. Album folder names
# can be in any format - the pipeline normalizes them to "YYYY Album Name (Edition)".
#
# -NoPublish stops after the steps and leaves the albums in .staging/<run>/ for
# inspection; Publish-Staged.ps1 -RunPath <that folder> publishes them later.
[CmdletBinding()]
param(
    [switch]$DryRun,
    [switch]$SkipConversion,
    [switch]$SkipArtistArtFetch,
    [switch]$SkipReCatalog,
    # Re-read tags for every file in the library instead of reusing cached rows
    # for untouched files. Only needed if the library was changed outside this
    # pipeline; Rebuild-Catalog.ps1 is the usual way to do that.
    [switch]$FullReCatalog,
    # Folder to take new music from (default: MUSIC_INTAKE). The unattended
    # runner passes its batch folder.
    [string]$IntakePath,
    [switch]$NoPublish,
    # Skip the trim (Trim-Intake.ps1): publish live albums, duplicate editions
    # and covered singles too, and supersede nothing.
    [switch]$NoTrim
)
# Common.ps1 sets $script:IntakePath, which is this parameter's variable too.
$intakeArg = $IntakePath
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')

$IntakePath = if ($intakeArg) { $intakeArg } else { $script:IntakePath }
if (-not (Test-Path -LiteralPath $IntakePath)) {
    # A missing -IntakePath is a typo; a missing default intake folder is a new library: make it.
    if ($intakeArg) { throw "intake folder not found at $IntakePath" }
    if (-not $DryRun) { New-Item -ItemType Directory -Path $IntakePath -Force | Out-Null }
    Write-Host "Intake ($IntakePath) is empty. Put new music there: <Artist>/<Album>/ or '<Artist> - <Album>/'."
    return
}
$intakeArtists = Get-ChildItem -LiteralPath $IntakePath -Directory -ErrorAction SilentlyContinue |
    Where-Object { -not (Test-IsSystemFolder $_.Name) }
if (-not $intakeArtists) {
    Write-Host "Intake ($IntakePath) is empty. Nothing to do."
    return
}

function Find-ChildCI {
    # Case-insensitive child lookup: on NFS, Test-Path would miss 'Album (live)'
    # next to an existing 'Album (Live)' and publish a second copy beside it.
    param([string]$Parent, [string]$Name)
    if (-not (Test-Path -LiteralPath $Parent)) { return $null }
    Get-ChildItem -LiteralPath $Parent -Force -ErrorAction SilentlyContinue |
        Where-Object { [string]::Equals($_.Name, $Name, [System.StringComparison]::OrdinalIgnoreCase) } |
        Select-Object -First 1
}

$runId      = Get-Date -Format 'yyyyMMdd-HHmmss'
$runPath    = Join-Path $script:StagingPath $runId
$staged     = New-Object System.Collections.Generic.List[object]
$collisions = New-Object System.Collections.Generic.List[object]
$unresolved = New-Object System.Collections.Generic.List[object]
$newArtists = New-Object System.Collections.Generic.HashSet[string]

Write-Host "=== Stage album leaves from $IntakePath into $runPath ==="

# Collect every (artist, leaf) pair before moving anything. A top-level folder
# that is itself an album leaf is a flat '<Artist> - <Album>' drop: without this
# it was taken as the artist name, an empty bogus artist folder was created in
# the library, and the album was skipped because Get-AlbumLeaves ignores the root.
$knownArtists = @(Get-ChildItem -LiteralPath $script:LibraryRoot -Directory -ErrorAction SilentlyContinue |
    Where-Object { $script:ExcludedTopLevel -notcontains $_.Name -and -not (Test-IsSystemFolder $_.Name) } |
    Select-Object -ExpandProperty Name)
$work = New-Object System.Collections.Generic.List[object]
foreach ($topDir in $intakeArtists) {
    if (Test-IsAlbumLeaf -Path $topDir.FullName) {
        $split = Split-ArtistAlbumFolder -FolderName $topDir.Name -KnownArtists $knownArtists
        if (-not $split) {
            $unresolved.Add([pscustomobject]@{ Src=$topDir.FullName; Reason="audio at top of intake, no 'Artist - Album' name" })
            Write-Host "  UNRESOLVED: $($topDir.Name) (audio at top of intake; move it under <intake>/<Artist>/)" -ForegroundColor Yellow
            continue
        }
        Write-Host "  flat album folder: $($topDir.Name) -> artist '$($split.Artist)'$(if (-not $split.Known) { ' (not in library)' }), album '$($split.Album)'"
        $work.Add([pscustomobject]@{ Artist=$split.Artist; LeafPath=$topDir.FullName; LeafName=$split.Album })
        continue
    }
    $leaves = Get-AlbumLeaves -ArtistDir $topDir
    if (-not $leaves) {
        Write-Host "  (no album leaves in $($topDir.Name))"
        continue
    }
    foreach ($leaf in $leaves) { $work.Add($leaf) }
}

foreach ($leaf in $work) {
    $artist = Resolve-LiveArtistName -Name $leaf.Artist -KnownArtists $knownArtists
    $isNew  = $knownArtists -notcontains $artist
    if ($isNew -and -not $newArtists.Contains($artist)) {
        [void]$newArtists.Add($artist)
        Write-Host "  NEW ARTIST: $artist"
    }

    $parsed = Parse-AlbumFolder -FolderName $leaf.LeafName -ArtistName $artist
    $newName = if ($parsed.Matched) {
        "$($parsed.Year) $(Normalize-EditionSuffix $parsed.Name)"
    } else {
        $leaf.LeafName
    }

    $hasFlac = [bool](Get-ChildItem -LiteralPath $leaf.LeafPath -Recurse -File -Filter '*.flac' -ErrorAction SilentlyContinue | Select-Object -First 1)

    $live = Find-ChildCI -Parent (Join-Path $script:LibraryRoot $artist) -Name $newName
    if ($live) {
        $collisions.Add([pscustomobject]@{ Src=$leaf.LeafPath; Dst=$live.FullName; Reason='already in the library' })
        Write-Host "  COLLISION: $newName (already in $artist)" -ForegroundColor Yellow
        continue
    }
    $stageArtist = Join-Path $runPath $artist
    $stageDst    = Join-Path $stageArtist $newName
    if (Find-ChildCI -Parent $stageArtist -Name $newName) {
        $collisions.Add([pscustomobject]@{ Src=$leaf.LeafPath; Dst=$stageDst; Reason='another intake folder normalizes to the same album' })
        Write-Host "  COLLISION: $newName (twice in this intake)" -ForegroundColor Yellow
        continue
    }
    if ($DryRun) {
        Write-Host "  WHATIF: $($leaf.LeafName) -> $artist/$newName"
        continue
    }
    try {
        if (-not (Test-Path -LiteralPath $stageArtist)) { New-Item -ItemType Directory -Path $stageArtist -Force | Out-Null }
        Move-Item -LiteralPath $leaf.LeafPath -Destination $stageDst -ErrorAction Stop
        $staged.Add([pscustomobject]@{ Artist=$artist; Src=$leaf.LeafPath; NewName=$newName; New=$isNew; Flac=$hasFlac })
        Write-Host "  staged: $artist/$newName"
    } catch {
        $collisions.Add([pscustomobject]@{ Src=$leaf.LeafPath; Dst=$stageDst; Reason="$_" })
    }
}

# Sweep empty intake subfolders (and the artist wrappers if now empty)
if (-not $DryRun) {
    foreach ($artistDir in $intakeArtists) {
        if (-not (Test-Path -LiteralPath $artistDir.FullName)) { continue }
        Get-ChildItem -LiteralPath $artistDir.FullName -Directory -Recurse -ErrorAction SilentlyContinue |
            Sort-Object { $_.FullName.Length } -Descending | ForEach-Object {
                if (Test-Path -LiteralPath $_.FullName) {
                    $any = Get-ChildItem -LiteralPath $_.FullName -Force -ErrorAction SilentlyContinue
                    if (-not $any) { Remove-Item -LiteralPath $_.FullName -Force }
                }
            }
        $remaining = Get-ChildItem -LiteralPath $artistDir.FullName -Force -ErrorAction SilentlyContinue
        if (-not $remaining) { Remove-Item -LiteralPath $artistDir.FullName -Force }
    }
}

if ($DryRun) {
    Write-Host ""
    Write-Host "(dry run done; downstream scripts not invoked)"
    return
}

if ($staged.Count -eq 0) {
    Write-Host ""
    Write-Host "Nothing was staged ($($collisions.Count) collisions, $($unresolved.Count) unresolved). Resolve them and re-run."
    return
}

# Every step below walks $script:RootPath, which Common.ps1 takes from
# MUSIC_ROOT: point it at this run's staging folder so they see only the new
# albums. Restored afterwards, so the catalog update walks the library again.
$prevRoot = $env:MUSIC_ROOT
$env:MUSIC_ROOT = $runPath
$tagPasses = New-Object System.Collections.Generic.List[object]
$trim = $null
$stagedCount = $staged.Count
try {
    Write-Host ""
    Write-Host "=== Track file names (NN - Title) ==="
    & (Join-Path $PSScriptRoot 'Rename-Tracks.ps1')

    # Right after renaming (the track titles it compares come from the file
    # names) and before the slow steps, so nothing is converted or tagged only
    # to be quarantined.
    if (-not $NoTrim) {
        Write-Host ""
        Write-Host "=== Trim against the library (live, duplicate editions, covered or unpopular singles) ==="
        $trim = & (Join-Path $PSScriptRoot 'Trim-Intake.ps1') -RunPath $runPath
        $gone = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
        foreach ($t in $trim.Trimmed) { [void]$gone.Add("$($t.Artist)|$($t.Album)") }
        $keep = @($staged | Where-Object { -not $gone.Contains("$($_.Artist)|$($_.NewName)") })
        $staged.Clear(); foreach ($s in $keep) { $staged.Add($s) }
        foreach ($a in @($newArtists)) {
            if (-not ($staged | Where-Object Artist -eq $a)) { [void]$newArtists.Remove($a) }
        }
    }

    Write-Host ""
    Write-Host "=== Album artwork (cover.jpg) ==="
    & (Join-Path $PSScriptRoot 'Normalize-AlbumArt.ps1')

    Write-Host ""
    Write-Host "=== Embedded album art ==="
    & (Join-Path $PSScriptRoot 'Extract-EmbeddedArt.ps1')

    if (-not $SkipConversion) {
        $haveFfmpeg = Get-Command ffmpeg -ErrorAction SilentlyContinue
        if (-not $haveFfmpeg) {
            Write-Host ""
            Write-Host "ffmpeg not on PATH - skipping lossless conversion."
        } else {
            Write-Host ""
            Write-Host "=== Lossless to MP3 ==="
            & (Join-Path $PSScriptRoot 'Convert-Lossless.ps1') -BatchSize 50
        }
    }

    if ($newArtists.Count -gt 0 -and -not $SkipArtistArtFetch) {
        Write-Host ""
        Write-Host "=== Artwork for new artists ==="
        Write-Host "New artists: $((($newArtists) -join ', '))"
        & (Join-Path $PSScriptRoot 'Get-ArtistArtwork.ps1') -Artist @($newArtists)
    }

    # Freshly converted files do not fully normalize in one pass (the year in
    # particular can stay unset while a pass reports Changed=N, Errors=0), so
    # repeat per artist until a pass changes nothing. Three passes always have.
    Write-Host ""
    Write-Host "=== Tags ==="
    $tagsReport = Join-Path $script:ReportsPath 'tags.md'
    foreach ($a in ($staged | Select-Object -ExpandProperty Artist -Unique)) {
        $changed = -1; $errors = 0; $pass = 0
        while ($changed -ne 0 -and $pass -lt 4) {
            $pass++
            & (Join-Path $PSScriptRoot 'Normalize-Tags.ps1') -Artist $a
            $text = Get-Content -LiteralPath $tagsReport -Raw -ErrorAction SilentlyContinue
            $changed = if ($text -match 'Files changed:\s+(\d+)') { [int]$Matches[1] } else { 0 }
            $errors  = if ($text -match 'Errors:\s+(\d+)') { [int]$Matches[1] } else { 0 }
        }
        $noCover = if ($text -match 'Albums w/o cover:\s+(\d+)') { [int]$Matches[1] } else { 0 }
        $noYear  = if ($text -match 'Unparsed year:\s+(\d+)') { [int]$Matches[1] } else { 0 }
        $tagPasses.Add([pscustomobject]@{ Artist=$a; Passes=$pass; Converged=($changed -eq 0); Errors=$errors; NoCover=$noCover; UnparsedYear=$noYear })
        if ($changed -ne 0) { Write-Host "  WARNING: tags did not settle for $a after $pass passes" -ForegroundColor Yellow }
    }
} finally {
    $env:MUSIC_ROOT = $prevRoot
}

$published = $null
if (-not $NoPublish) {
    Write-Host ""
    $published = & (Join-Path $PSScriptRoot 'Publish-Staged.ps1') -RunPath $runPath -SkipReCatalog:$SkipReCatalog -FullReCatalog:$FullReCatalog
}

Write-Host ""
Write-Host "=== Intake complete ==="
Write-Host "  Albums staged:    $stagedCount"
if ($trim) {
    Write-Host "  Trimmed:          $($trim.Trimmed.Count) (quarantined: .quarantine/trim/$runId)"
}
if ($published) {
    Write-Host "  Albums published: $($published.Published.Count)"
    if ($published.Superseded.Count -gt 0) {
        Write-Host "  Superseded:       $($published.Superseded.Count) library release(s) (quarantined: .quarantine/trim/$runId)"
    }
    if ($published.Collisions.Count -gt 0) {
        Write-Host "  Left in staging:  $($published.Collisions.Count) ($runPath)" -ForegroundColor Yellow
    }
} else {
    Write-Host "  NOT published (-NoPublish). Inspect $runPath, then:" -ForegroundColor Yellow
    Write-Host "    pwsh -NoProfile -File '$(Join-Path $PSScriptRoot 'Publish-Staged.ps1')' -RunPath '$runPath'"
}
Write-Host "  Collisions:       $($collisions.Count)"
if ($unresolved.Count -gt 0) {
    Write-Host "  Unresolved:       $($unresolved.Count) (left in intake)" -ForegroundColor Yellow
}
if ($newArtists.Count -gt 0) {
    Write-Host "  New artists:      $((($newArtists | Sort-Object) -join ', '))"
}

# One line in reports/history.md
$note = "Intake: $stagedCount albums staged, $(if ($trim) { "$($trim.Trimmed.Count) trimmed, " })$(if ($published) { "$($published.Published.Count) published, $($published.Superseded.Count) superseded" } else { 'not published' }), $($collisions.Count) collisions"
if ($newArtists.Count -gt 0) { $note += "; new artists: $((($newArtists | Sort-Object) -join ', '))" }
Add-HistoryLine -Source 'Process-Intake' -Note $note

# Per-run report (Markdown for people, JSON for the unattended runner)
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Intake run - $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Intake:          $IntakePath")
[void]$sb.AppendLine("- Staging:         $runPath")
[void]$sb.AppendLine("- Albums staged:   $stagedCount")
[void]$sb.AppendLine("- Trimmed:         $(if ($trim) { "$($trim.Trimmed.Count) (details: trim-$runId.md)" } else { 'no (-NoTrim)' })")
[void]$sb.AppendLine("- Superseded:      $(if ($published) { $published.Superseded.Count } else { 'at publish' })")
[void]$sb.AppendLine("- Published:       $(if ($published) { $published.Published.Count } else { 'no (-NoPublish)' })")
[void]$sb.AppendLine("- Collisions:      $($collisions.Count)")
[void]$sb.AppendLine("- Unresolved:      $($unresolved.Count)")
[void]$sb.AppendLine("- New artists:    $((($newArtists | Sort-Object) -join ', '))")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Staged")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | New folder | New artist | Lossless |")
[void]$sb.AppendLine("|---|---|---|---|")
foreach ($m in $staged) { [void]$sb.AppendLine("| $($m.Artist) | $($m.NewName) | $(if ($m.New) { 'yes' }) | $(if ($m.Flac) { 'yes' }) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Trimmed (quarantined to .quarantine/trim/$runId)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Release | Why |")
[void]$sb.AppendLine("|---|---|---|")
if ($trim) { foreach ($t in $trim.Trimmed) { [void]$sb.AppendLine("| $($t.Artist) | $($t.Album) | $($t.Reason) |") } }
if ($published) { foreach ($s in $published.Superseded) { [void]$sb.AppendLine("| $($s.Artist) | $($s.Path) (was in the library) | superseded: $($s.Reason) |") } }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Tag passes")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Passes | Converged | Errors | Albums w/o cover | Unparsed year |")
[void]$sb.AppendLine("|---|---:|---|---:|---:|---:|")
foreach ($p in $tagPasses) { [void]$sb.AppendLine("| $($p.Artist) | $($p.Passes) | $($p.Converged) | $($p.Errors) | $($p.NoCover) | $($p.UnparsedYear) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Collisions")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Source | Destination | Reason |")
[void]$sb.AppendLine("|---|---|---|")
foreach ($c in $collisions) {
    [void]$sb.AppendLine("| $((Get-RelativePath $c.Src)) | $((Get-RelativePath $c.Dst)) | $($c.Reason) |")
}
if ($published -and $published.Collisions.Count -gt 0) {
    foreach ($c in $published.Collisions) {
        [void]$sb.AppendLine("| $((Get-RelativePath $c.Src)) | $((Get-RelativePath $c.Dst)) | publish: $($c.Reason) |")
    }
}
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Unresolved (left in intake)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Source | Reason |")
[void]$sb.AppendLine("|---|---|")
foreach ($u in $unresolved) {
    [void]$sb.AppendLine("| $((Get-RelativePath $u.Src)) | $($u.Reason) |")
}
$reportName = "intake-$runId"
Write-UTF8 -Path (Join-Path $script:ReportsPath "$reportName.md") -Content $sb.ToString()
$json = [pscustomobject]@{
    run         = $runId
    intake      = $IntakePath
    staging     = $runPath
    # .ToArray(), not @(): see the note at the end of Publish-Staged.ps1
    staged      = $staged.ToArray()
    trimmed     = if ($trim) { $trim.Trimmed } else { @() }
    superseding = if ($trim) { $trim.Superseding } else { @() }
    superseded  = if ($published) { $published.Superseded } else { @() }
    published   = if ($published) { $published.Published } else { $null }
    collisions  = [object[]]$collisions.ToArray() + [object[]]$(if ($published) { $published.Collisions } else { @() })
    unresolved  = $unresolved.ToArray()
    new_artists = [string[]]($newArtists | Sort-Object)
    tag_passes  = $tagPasses.ToArray()
}
Write-UTF8 -Path (Join-Path $script:ReportsPath "$reportName.json") -Content ($json | ConvertTo-Json -Depth 5)
Write-Host "  Run report:       $(Join-Path $script:ReportsPath "$reportName.md") (+ .json)"
