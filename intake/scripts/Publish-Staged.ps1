# Publish-Staged.ps1: publish one Process-Intake staging run (.staging/<run>/)
# into the library, then update the catalog. Called by Process-Intake unless it ran with -NoPublish.
#
# Each album goes in with ONE rename: an album of a known artist is renamed to
# <library>/<Artist>/<Album>; a new artist's whole folder (albums plus the
# folder/backdrop/logo art Get-ArtistArtwork fetched) is renamed to <library>/<Artist>.
# Staging is on the same filesystem as the library, so anything reading the
# library sees a finished album appear, never a half-copied or half-tagged one.
#
# Anything that would overwrite an existing folder is left in staging and
# reported; nothing is ever merged or replaced. Writes the pipeline output only
# to the host; the one object returned is the result (Published, Collisions).
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$RunPath,
    [switch]$SkipReCatalog,
    [switch]$FullReCatalog,
    [switch]$DryRun
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')

$RunPath = [System.IO.Path]::GetFullPath($RunPath)
$stagingRoot = [System.IO.Path]::GetFullPath($script:StagingPath).TrimEnd('\', '/') + [System.IO.Path]::DirectorySeparatorChar
if (-not $RunPath.StartsWith($stagingRoot, [System.StringComparison]::OrdinalIgnoreCase)) {
    throw "Refusing to publish $RunPath - not under $($script:StagingPath)"
}
if (-not (Test-Path -LiteralPath $RunPath)) { throw "Staging run not found: $RunPath" }

function Find-ChildCI {
    param([string]$Parent, [string]$Name)
    if (-not (Test-Path -LiteralPath $Parent)) { return $null }
    Get-ChildItem -LiteralPath $Parent -Force -ErrorAction SilentlyContinue |
        Where-Object { [string]::Equals($_.Name, $Name, [System.StringComparison]::OrdinalIgnoreCase) } |
        Select-Object -First 1
}

function Get-UnfinishedReason {
    # A step that failed part-way leaves its traces in the album: Convert-Lossless
    # keeps the .flac and an .mp3.tmp when a conversion fails. Such an album stays in
    # staging - publishing it would put a FLAC/MP3 mix into the library.
    param([string]$AlbumPath)
    $files = Get-ChildItem -LiteralPath $AlbumPath -File -Recurse -Force -ErrorAction SilentlyContinue
    $tmp  = @($files | Where-Object { $_.Name -like '*.tmp' })
    $flac = @($files | Where-Object { $_.Extension -eq '.flac' })
    $why = @()
    if ($tmp)  { $why += "$($tmp.Count) leftover .tmp file(s)" }
    if ($flac) { $why += "$($flac.Count) unconverted .flac file(s)" }
    if ($why) { return "unfinished: $($why -join ', ')" }
    return $null
}

$published  = New-Object System.Collections.Generic.List[object]
$collisions = New-Object System.Collections.Generic.List[object]
$superseded = New-Object System.Collections.Generic.List[object]

# Trim-Intake.ps1's list of library releases this run replaces. Read now:
# the run folder is removed once everything in it is published.
$trimPlanPath = Join-Path $RunPath '.trim-plan.json'
$trimPlan = if (Test-Path -LiteralPath $trimPlanPath) { Get-Content -LiteralPath $trimPlanPath -Raw -Encoding utf8 | ConvertFrom-Json } else { $null }
$liveArtists = @(Get-ChildItem -LiteralPath $script:LibraryRoot -Directory -ErrorAction SilentlyContinue |
    Where-Object { $script:ExcludedTopLevel -notcontains $_.Name -and -not (Test-IsSystemFolder $_.Name) } |
    Select-Object -ExpandProperty Name)

# Baseline for the re-catalog delta, taken before anything enters the library.
if (-not $DryRun -and -not $SkipReCatalog) {
    $tracksCsv = Join-Path $script:CatalogPath 'tracks.csv'
    if (Test-Path -LiteralPath $tracksCsv) {
        Copy-Item -LiteralPath $tracksCsv -Destination (Join-Path $script:CatalogPath 'tracks.before.csv') -Force
        Write-Host "Snapshot: tracks.csv -> tracks.before.csv (re-catalog baseline)"
    } else {
        Write-Host "No tracks.csv yet: the catalog is built from scratch after publishing."
        Remove-Item -LiteralPath (Join-Path $script:CatalogPath 'tracks.before.csv') -ErrorAction SilentlyContinue
    }
}

Write-Host "=== Publish: $RunPath -> $($script:LibraryRoot) ==="
foreach ($artistDir in (Get-ChildItem -LiteralPath $RunPath -Directory | Where-Object { -not (Test-IsSystemFolder $_.Name) })) {
    $artist = Resolve-LiveArtistName -Name $artistDir.Name -KnownArtists $liveArtists
    $liveArtist = Join-Path $script:LibraryRoot $artist
    if ($liveArtists -notcontains $artist) {
        $albums = @(Get-ChildItem -LiteralPath $artistDir.FullName -Directory | Where-Object { -not (Test-IsSystemFolder $_.Name) } | Select-Object -ExpandProperty Name)
        # A new artist goes in as one folder, so one unfinished album holds back all of it.
        $why = $albums | ForEach-Object { $r = Get-UnfinishedReason (Join-Path $artistDir.FullName $_); if ($r) { "$_ - $r" } }
        if ($why) {
            $collisions.Add([pscustomobject]@{ Src=$artistDir.FullName; Dst=$liveArtist; Reason=($why -join '; ') })
            Write-Host "  HELD: new artist $artist left in staging ($($why -join '; '))" -ForegroundColor Yellow
            continue
        }
        if ($DryRun) { Write-Host "  WHATIF new artist: $artist ($($albums.Count) albums)"; continue }
        try {
            Move-Item -LiteralPath $artistDir.FullName -Destination $liveArtist -ErrorAction Stop
            foreach ($al in $albums) { $published.Add([pscustomobject]@{ Artist=$artist; Album=$al; NewArtist=$true }) }
            Write-Host "  published new artist: $artist ($($albums.Count) albums)"
        } catch {
            $collisions.Add([pscustomobject]@{ Src=$artistDir.FullName; Dst=$liveArtist; Reason="$_" })
        }
        continue
    }
    foreach ($albumDir in (Get-ChildItem -LiteralPath $artistDir.FullName -Directory | Where-Object { -not (Test-IsSystemFolder $_.Name) })) {
        $dst = Join-Path $liveArtist $albumDir.Name
        if (Find-ChildCI -Parent $liveArtist -Name $albumDir.Name) {
            $collisions.Add([pscustomobject]@{ Src=$albumDir.FullName; Dst=$dst; Reason='destination already exists' })
            Write-Host "  COLLISION: $artist/$($albumDir.Name) already in the library; left in staging" -ForegroundColor Yellow
            continue
        }
        $why = Get-UnfinishedReason $albumDir.FullName
        if ($why) {
            $collisions.Add([pscustomobject]@{ Src=$albumDir.FullName; Dst=$dst; Reason=$why })
            Write-Host "  HELD: $artist/$($albumDir.Name) left in staging ($why)" -ForegroundColor Yellow
            continue
        }
        if ($DryRun) { Write-Host "  WHATIF: $artist/$($albumDir.Name)"; continue }
        try {
            Move-Item -LiteralPath $albumDir.FullName -Destination $dst -ErrorAction Stop
            $published.Add([pscustomobject]@{ Artist=$artist; Album=$albumDir.Name; NewArtist=$false })
            Write-Host "  published: $artist/$($albumDir.Name)"
        } catch {
            $collisions.Add([pscustomobject]@{ Src=$albumDir.FullName; Dst=$dst; Reason="$_" })
        }
    }
    # Artist-level files for a known artist stay behind: the live folder's own
    # artwork wins, and Get-ArtistArtwork only runs for new artists anyway.
    $left = Get-ChildItem -LiteralPath $artistDir.FullName -Force -ErrorAction SilentlyContinue | Where-Object { -not (Test-IsSystemFolder $_.Name) }
    if (-not $left -and -not $DryRun) { Remove-Item -LiteralPath $artistDir.FullName -Recurse -Force }
}
if (-not $DryRun -and -not (Get-ChildItem -LiteralPath $RunPath -Force -ErrorAction SilentlyContinue | Where-Object { -not (Test-IsSystemFolder $_.Name) })) {
    Remove-Item -LiteralPath $RunPath -Recurse -Force
}

# Superseded library releases go to quarantine, each only once a release that
# replaces it is in the library (one held back in staging keeps the old one).
if ($trimPlan -and $trimPlan.supersede) {
    $runId = Split-Path -Leaf $RunPath
    $quarantine = Join-Path (Join-Path $script:QuarantinePath 'trim') $runId
    $pub = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($p in $published) { [void]$pub.Add("$($p.Artist)|$($p.Album)") }
    Write-Host ""
    Write-Host "=== Superseded library releases -> $quarantine ==="
    foreach ($s in $trimPlan.supersede) {
        $by = @($s.by | Where-Object { $pub.Contains("$($s.artist)|$_") })
        if (-not $by) { Write-Host "  kept $($s.path): what replaces it was not published"; continue }
        $src = ConvertFrom-CatalogPath $s.path
        if (-not (Test-Path -LiteralPath $src)) { continue }
        if ($DryRun) { Write-Host "  WHATIF supersede: $($s.path) ($($s.reason))"; continue }
        $dst = Join-Path $quarantine ($s.path -replace '\\', [System.IO.Path]::DirectorySeparatorChar)
        try {
            [void][IO.Directory]::CreateDirectory((Split-Path -Parent $dst))
            Move-Item -LiteralPath $src -Destination $dst -ErrorAction Stop
        } catch {
            Write-Host "  FAILED to supersede $($s.path): $_" -ForegroundColor Yellow
            continue
        }
        # folders the move left empty (a grouping folder, never the artist)
        $parent = Split-Path -Parent $src
        while ((Get-RelativePath -Path $parent -Base $script:LibraryRoot) -match '[\\/]' -and
               -not (Get-ChildItem -LiteralPath $parent -Force)) {
            Remove-Item -LiteralPath $parent; $parent = Split-Path -Parent $parent
        }
        $m = Join-Path $quarantine 'manifest.tsv'
        if (-not (Test-Path -LiteralPath $m)) { Write-UTF8 -Path $m -Content "path`tartist`trelease`ttype`taction`ttracks`treason`n" }
        $line = (@($s.path, $s.artist, $s.album, $s.type, 'superseded at publish', $s.tracks, $s.reason) -join "`t") + "`n"
        [System.IO.File]::AppendAllText($m, $line, (New-Object System.Text.UTF8Encoding($false)))
        $superseded.Add([pscustomobject]@{ Path = $s.path; Artist = $s.artist; Album = $s.album; Reason = $s.reason; By = $by })
        Write-Host "  superseded: $($s.path) ($($s.reason))"
    }
}

if (-not $DryRun -and -not $SkipReCatalog -and $published.Count -gt 0) {
    Write-Host ""
    Write-Host "=== Catalog ($(if ($FullReCatalog) { 'full' } else { 'incremental' })) ==="
    & (Join-Path $PSScriptRoot 'Update-Catalog.ps1') -Incremental:(-not $FullReCatalog) | Out-Host
}

Write-Host ""
Write-Host "Published $($published.Count) album(s); $($collisions.Count) left in staging; $($superseded.Count) library release(s) superseded."
# .ToArray(), not @(): @() of an empty generic List inside a hashtable literal
# throws "Argument types do not match" in pwsh 7.6.
[pscustomobject]@{ Published = $published.ToArray(); Collisions = $collisions.ToArray(); Superseded = $superseded.ToArray() }
