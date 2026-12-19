# Trim-Intake.ps1: keep the library slim as it grows. Compares one staging run
# with the library and quarantines what the library doesn't need. Called by
# Process-Intake.ps1 right after the track renaming, before the slow steps, so
# nothing is converted or tagged only to be thrown away (-NoTrim turns it off).
#
# The policy (lib/Trim.ps1):
#   - live albums go
#   - an edition of an album already in the library: the most complete edition
#     stays. A new edition with nothing new goes. A new edition that has
#     everything an old one has supersedes it (ties keep what's there).
#   - compilations, splits, demos, promos go when every song is on a kept album
#   - singles and EPs go when every song is on an album; otherwise a release
#     from this year or last stays (its album usually follows, and then
#     supersedes it), and an older one stays only when its best song has
#     -MinShare of the artist's ListenBrainz listeners (lib/Popularity.ps1, no
#     key). One it can't rank stays.
#   - a library single/EP/compilation/demo whose songs are now all on a new
#     album is superseded by it
#
# What happens:
#   - staged releases that go are moved now, to .quarantine/trim/<run>/<Artist>/
#   - superseded library releases are only listed, in <run>/.trim-plan.json:
#     Publish-Staged.ps1 moves each one to the same quarantine folder once the
#     release that replaces it is in the library, and before it re-catalogs
#   - every move is a rename inside the library and is logged in manifest.tsv there.
#     To undo one, move the folder back and re-catalog.
#
# Report: reports/trim-<run>.md. Returns an object with Trimmed
# (staged releases quarantined), Superseding (library releases to go at
# publish) and Kept (staged releases the policy looked at and kept, with why).
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$RunPath,
    [switch]$DryRun,
    # A single/EP with songs on no album stays when its best such song has at
    # least this share of the artist's ListenBrainz listeners (TRIM_MIN_SHARE).
    [double]$MinShare = $(if ($env:TRIM_MIN_SHARE) { [double]::Parse($env:TRIM_MIN_SHARE, [cultureinfo]::InvariantCulture) } else { 0.02 }),
    # Singles/EPs released this many years back or later are kept unranked (TRIM_RECENT_YEARS).
    [int]$RecentYears = $(if ($env:TRIM_RECENT_YEARS) { [int]$env:TRIM_RECENT_YEARS } else { 1 })
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')
. (Join-Path $PSScriptRoot 'lib\Trim.ps1')
. (Join-Path $PSScriptRoot 'lib\Deezer.ps1')
. (Join-Path $PSScriptRoot 'lib\Popularity.ps1')
try { Import-TagLib } catch { Write-Host "Trim: $_ (song lengths unknown)" -ForegroundColor Yellow }

$RunPath = [System.IO.Path]::GetFullPath($RunPath)
$stagingRoot = [System.IO.Path]::GetFullPath($script:StagingPath).TrimEnd('\', '/') + [System.IO.Path]::DirectorySeparatorChar
if (-not $RunPath.StartsWith($stagingRoot, [System.StringComparison]::OrdinalIgnoreCase)) {
    throw "Refusing to trim $RunPath - not under $($script:StagingPath)"
}
if (-not (Test-Path -LiteralPath $RunPath)) { throw "Staging run not found: $RunPath" }
$runId = Split-Path -Leaf $RunPath
$quarantine = Join-Path (Join-Path $script:QuarantinePath 'trim') $runId

$liveArtists = @(Get-ChildItem -LiteralPath $script:LibraryRoot -Directory -ErrorAction SilentlyContinue |
    Where-Object { $script:ExcludedTopLevel -notcontains $_.Name -and -not (Test-IsSystemFolder $_.Name) } |
    Select-Object -ExpandProperty Name)
$runArtists = @(Get-ChildItem -LiteralPath $RunPath -Directory | Where-Object { -not (Test-IsSystemFolder $_.Name) })
if (-not $runArtists) {
    Write-Host "Trim: nothing staged in $RunPath"
    return [pscustomobject]@{ Trimmed = @(); Superseding = @(); Kept = @() }
}

# ---------------------------------------------------------------- releases
$durations = @{}
$durationOf = {
    param($t)
    if (-not $durations.ContainsKey($t.Path)) {
        $d = 0
        try { $f = [TagLib.File]::Create($t.Path); $d = $f.Properties.Duration.TotalSeconds; $f.Dispose() } catch { }
        $durations[$t.Path] = $d
    }
    return $durations[$t.Path]
}

function New-Release {
    param([string]$Artist, [string]$Name, $Year, [string]$Kind, [bool]$Staged, [string]$Path, [string]$Folder, [string]$CatPath)
    $type = Get-ReleaseType -Name $Name -Kind $Kind
    $cls = Get-AlbumClass $Name
    if (-not $cls) { $cls = switch ($type) { 'live' { 'live' } 'demo' { 'demo' } default { $null } } }
    [pscustomobject]@{
        Artist = $Artist; Name = $Name; Year = $Year; Type = $type; Class = $cls
        Edition = Get-EditionName $Name; Base = Get-EditionBase $Name
        Vinyl = [bool]($Name -match 'vinyl|\bLP\b'); Staged = $Staged
        Path = $Path; Folder = $Folder; CatPath = $CatPath
        Tracks = New-Object System.Collections.Generic.List[object]
        InGroup = $false; Action = $null; Reason = $null; By = @()
    }
}

function Add-Track {
    param($Release, [string]$Title, [string]$Path)
    $k = Get-SongKey -Title $Title -AlbumClass $Release.Class
    $Release.Tracks.Add([pscustomobject]@{ Title = $Title; Base = $k.Base; Cls = $k.Cls; Key = $k.Key; Path = $Path })
}

$releases = New-Object System.Collections.Generic.List[object]
$artistNames = @{}   # resolved name -> run folder
foreach ($dir in $runArtists) {
    $artist = Resolve-LiveArtistName -Name $dir.Name -KnownArtists $liveArtists
    $artistNames[$artist] = $dir
    foreach ($leaf in (Get-AlbumLeaves -ArtistDir $dir)) {
        $parsed = Parse-AlbumFolder -FolderName $leaf.LeafName -ArtistName $artist
        $grouping = if ($leaf.GroupingStack.Count -gt 0) { $leaf.GroupingStack[-1] } else { '' }
        $kind = Classify-AlbumKind -FolderName $leaf.LeafName -ParentGrouping $grouping
        $r = New-Release -Artist $artist -Name $(if ($parsed.Matched) { $parsed.Name } else { $leaf.LeafName }) -Year $parsed.Year `
            -Kind $kind -Staged $true -Path $leaf.LeafPath -Folder $leaf.LeafName -CatPath $null
        foreach ($f in (Get-AudioFiles -Path $leaf.LeafPath)) {
            Add-Track $r (Get-TrackTitle ([IO.Path]::GetFileNameWithoutExtension($f.Name))) $f.FullName
        }
        if ($r.Tracks.Count) { $releases.Add($r) }
    }
}

$tracksCsv = Join-Path $script:CatalogPath 'tracks.csv'
if (Test-Path -LiteralPath $tracksCsv) {
    $byAlbum = @{}
    foreach ($row in (Import-Csv -LiteralPath $tracksCsv)) {
        if (-not $artistNames.ContainsKey($row.artist)) { continue }
        $r = $byAlbum[$row.album_path]
        if (-not $r) {
            $local = ConvertFrom-CatalogPath $row.album_path
            if (-not (Test-Path -LiteralPath $local)) { continue }   # gone since the last catalog
            $r = New-Release -Artist $row.artist -Name $row.album_name -Year $row.album_year -Kind $row.album_kind `
                -Staged $false -Path $local -Folder (Split-Path -Leaf $local) -CatPath $row.album_path
            $byAlbum[$row.album_path] = $r
            $releases.Add($r)
        }
        Add-Track $r $row.title (ConvertFrom-CatalogPath $row.full_path)
    }
} else {
    Write-Host "Trim: no tracks.csv; comparing the staged releases only with each other" -ForegroundColor Yellow
}

function Get-Uncovered {
    # The tracks of $Release that none of $Kept has: not the same song, not a
    # studio song whose title the kept releases have in any version (or any
    # version at all with -AnyVersion, for demos), and no near-identical title.
    param($Release, $Kept, [switch]$AnyVersion)
    $keys = [System.Collections.Generic.HashSet[string]]::new()
    $bases = [System.Collections.Generic.HashSet[string]]::new()
    $pool = New-Object System.Collections.Generic.List[object]
    foreach ($k in $Kept) {
        if ($k -eq $Release) { continue }
        foreach ($t in $k.Tracks) { [void]$keys.Add($t.Key); [void]$bases.Add($t.Base); $pool.Add($t) }
    }
    $missing = foreach ($t in $Release.Tracks) {
        if ($AnyVersion) { if (-not $bases.Contains($t.Base)) { $t } }
        elseif (-not $keys.Contains($t.Key) -and -not ($t.Cls -eq 'studio' -and $bases.Contains($t.Base))) { $t }
    }
    if (-not $missing) { return @() }
    return @($missing | Where-Object { $t = $_; -not ($pool | Where-Object { Test-SameSong $t $_ $durationOf } | Select-Object -First 1) })
}

function Set-Action {
    param($Release, [string]$Action, [string]$Reason, $By = @())
    $Release.Action = $Action; $Release.Reason = $Reason; $Release.By = @($By)
}

# ---------------------------------------------------------------- live
foreach ($r in $releases | Where-Object { $_.Staged -and $_.Type -eq 'live' }) { Set-Action $r 'drop' 'live album' }

# ---------------------------------------------------------------- editions
$groups = $releases | Where-Object { $_.Type -in 'album', 'ep' } | Group-Object { "$($_.Artist)|$($_.Type)|$($_.Base)" }
foreach ($g in $groups) {
    if (-not ($g.Group | Where-Object Staged)) { continue }
    $editions = $g.Group | Group-Object Edition
    if ($editions.Count -lt 2) { continue }
    foreach ($r in $g.Group) { $r.InGroup = $true }
    $info = foreach ($e in $editions) {
        $keys = [System.Collections.Generic.HashSet[string]]::new()
        foreach ($p in $e.Group) { foreach ($t in $p.Tracks) { [void]$keys.Add($t.Key) } }
        [pscustomobject]@{
            Name = $e.Name; Parts = @($e.Group); Keys = $keys
            Count = $keys.Count; Studio = @($keys | Where-Object { $_.EndsWith('|studio') }).Count
            NotVinyl = -not ($e.Group | Where-Object Vinyl); InLibrary = [bool]($e.Group | Where-Object { -not $_.Staged })
            Staged = [bool]($e.Group | Where-Object Staged)
        }
    }
    # most songs, then most studio songs, then not a vinyl rip, then what's already there
    $keeper = $info | Sort-Object Count, Studio, NotVinyl, InLibrary -Descending | Select-Object -First 1
    $keeperShell = [pscustomobject]@{ Tracks = @($keeper.Parts | ForEach-Object { $_.Tracks }) }
    foreach ($e in $info) {
        if ($e -eq $keeper) { continue }
        foreach ($p in $e.Parts) {
            $unique = @(Get-Uncovered -Release $p -Kept @($keeperShell))
            if ($p.Staged) {
                if (-not $unique) { Set-Action $p 'drop' "every song is on '$($keeper.Name)'" }
                else { Set-Action $p 'keep' "$($unique.Count) song(s) not on '$($keeper.Name)'" }
            } elseif ($keeper.Staged -and -not $unique) {
                Set-Action $p 'supersede' "every song is on the new '$($keeper.Name)'" @($keeper.Parts | Where-Object Staged | ForEach-Object Folder)
            }
        }
    }
}

# ---------------------------------------------------------------- what's kept
function Get-Kept {
    param([switch]$Before, [string[]]$Types = @('album', 'ep'))
    $releases | Where-Object {
        $_.Type -in $Types -and $(if ($Before) { -not $_.Staged } else { $_.Action -notin 'drop', 'supersede' })
    }
}
$keptNow = @(Get-Kept); $keptBefore = @(Get-Kept -Before)
$albumsNow = @(Get-Kept -Types album); $albumsBefore = @(Get-Kept -Before -Types album)

function Test-SinglesLike { param($r) $r.Type -eq 'single' -or ($r.Type -eq 'ep' -and -not $r.InGroup) }

# ---------------------------------------------------------------- compilations, demos (staged)
foreach ($r in $releases | Where-Object { $_.Staged -and -not $_.Action -and $_.Type -in 'compilation', 'demo' }) {
    $missing = @(Get-Uncovered -Release $r -Kept $keptNow -AnyVersion:($r.Type -eq 'demo'))
    if (-not $missing) { Set-Action $r 'drop' 'every song is on a kept album' }
    else { Set-Action $r 'keep' "$($missing.Count) song(s) found nowhere else" }
}

# ---------------------------------------------------------------- singles and EPs (staged)
$artistPop = @{}   # artist -> @{ Mbid; Users; Why } (lib\Popularity.ps1)
$thisYear = (Get-Date).Year
foreach ($r in $releases | Where-Object { $_.Staged -and -not $_.Action -and (Test-SinglesLike $_) }) {
    $excl = @(Get-Uncovered -Release $r -Kept $albumsNow)
    if (-not $excl) { Set-Action $r 'drop' 'every song is on an album'; continue }
    $n = "$($excl.Count) song(s) on no album"
    if ($r.Year -and [int]$r.Year -ge $thisYear - $RecentYears) { Set-Action $r 'keep' "$n; recent, its album may follow"; continue }
    if (-not $artistPop.ContainsKey($r.Artist)) {
        $folders = @($releases | Where-Object { $_.Artist -eq $r.Artist } | ForEach-Object Folder)
        $artistPop[$r.Artist] = Get-ArtistPopularity -Name $r.Artist -AlbumFolders $folders
    }
    $ap = $artistPop[$r.Artist]
    if ($ap.Users -le 0) { Set-Action $r 'keep' "$n; not ranked ($($ap.Why))"; continue }
    $best = 0; $bestTitle = $null
    try {
        foreach ($t in $excl) {
            $l = Get-SongListeners -ArtistMbid $ap.Mbid -Title $t.Title
            if ($l -gt $best) { $best = $l; $bestTitle = $t.Title }
        }
    } catch {
        # a failed lookup is not a song nobody plays: keep what couldn't be ranked
        Set-Action $r 'keep' "$n; not ranked (lookup failed: $($_.Exception.Message))"; continue
    }
    $share = $best / $ap.Users
    $pct = '{0:0.##}%' -f ($share * 100)
    $what = if ($bestTitle) { "best is '$bestTitle' at $pct of the artist's ListenBrainz listeners" } else { 'none of them on ListenBrainz' }
    if ($share -lt $MinShare) { Set-Action $r 'drop' "$n; $what" }
    else { Set-Action $r 'keep' "$n; $what" }
}

# ---------------------------------------------------------------- library releases a new album covers
foreach ($r in $releases | Where-Object { -not $_.Staged -and -not $_.Action }) {
    $single = Test-SinglesLike $r
    if (-not $single -and $r.Type -notin 'compilation', 'demo') { continue }
    $now = if ($single) { $albumsNow } else { $keptNow }
    $before = if ($single) { $albumsBefore } else { $keptBefore }
    $demo = $r.Type -eq 'demo'
    if (@(Get-Uncovered -Release $r -Kept $now -AnyVersion:$demo).Count) { continue }
    if (-not @(Get-Uncovered -Release $r -Kept $before -AnyVersion:$demo).Count) { continue }  # covered already: not this run's business
    $bases = [System.Collections.Generic.HashSet[string]]::new([string[]]@($r.Tracks | ForEach-Object Base))
    $by = @($now | Where-Object { $_.Staged -and ($_.Tracks | Where-Object { $bases.Contains($_.Base) }) } | ForEach-Object Folder)
    Set-Action $r 'supersede' "every song is now on $(($by | ForEach-Object { "'$_'" }) -join ', ')" $by
}

# ---------------------------------------------------------------- apply
function Add-ManifestLine {
    param([string]$Rel, $Release, [string]$Action)
    if ($DryRun) { return }
    $m = Join-Path $quarantine 'manifest.tsv'
    if (-not (Test-Path -LiteralPath $m)) { Write-UTF8 -Path $m -Content "path`tartist`trelease`ttype`taction`ttracks`treason`n" }
    $line = (@($Rel, $Release.Artist, $Release.Name, $Release.Type, $Action, $Release.Tracks.Count, $Release.Reason) -join "`t") + "`n"
    [System.IO.File]::AppendAllText($m, $line, (New-Object System.Text.UTF8Encoding($false)))
}

$trimmed = New-Object System.Collections.Generic.List[object]
foreach ($r in $releases | Where-Object { $_.Staged -and $_.Action -eq 'drop' }) {
    $rel = Get-RelativePath -Path $r.Path -Base $RunPath
    $dst = Join-Path $quarantine $rel
    Write-Host "  TRIM: $($r.Artist)\$($r.Folder) - $($r.Reason)"
    if (-not $DryRun) {
        [void][IO.Directory]::CreateDirectory((Split-Path -Parent $dst))
        Move-Item -LiteralPath $r.Path -Destination $dst -ErrorAction Stop
        Add-ManifestLine ($rel -replace '/', '\') $r 'trimmed at intake'
    }
    $trimmed.Add([pscustomobject]@{ Artist = $r.Artist; Album = $r.Folder; Type = $r.Type; Reason = $r.Reason })
}

# An artist folder left with no albums (all of a new artist's releases went):
# its artwork and leftovers follow the albums, so no empty artist is published.
if (-not $DryRun) {
    foreach ($dir in $runArtists) {
        if (-not (Test-Path -LiteralPath $dir.FullName)) { continue }
        if (Get-AlbumLeaves -ArtistDir $dir) { continue }
        $dst = Join-Path $quarantine $dir.Name
        [void][IO.Directory]::CreateDirectory($dst)
        foreach ($child in Get-ChildItem -LiteralPath $dir.FullName -Force) {
            $target = Join-Path $dst $child.Name
            if (Test-Path -LiteralPath $target) { continue }
            Move-Item -LiteralPath $child.FullName -Destination $target
        }
        if (-not (Get-ChildItem -LiteralPath $dir.FullName -Force)) { Remove-Item -LiteralPath $dir.FullName }
    }
}

$superseding = @($releases | Where-Object { $_.Action -eq 'supersede' } | ForEach-Object {
    Write-Host "  SUPERSEDE at publish: $($_.CatPath) - $($_.Reason)"
    [pscustomobject]@{ path = $_.CatPath; artist = $_.Artist; album = $_.Name; type = $_.Type; tracks = $_.Tracks.Count; reason = $_.Reason; by = @($_.By) }
})
$planPath = Join-Path $RunPath '.trim-plan.json'
if (-not $DryRun) {
    if ($superseding) { Write-UTF8 -Path $planPath -Content (@{ run = $runId; supersede = $superseding } | ConvertTo-Json -Depth 5) }
    elseif (Test-Path -LiteralPath $planPath) { Remove-Item -LiteralPath $planPath }
}

$kept = @($releases | Where-Object { $_.Staged -and $_.Action -eq 'keep' } |
    ForEach-Object { [pscustomobject]@{ Artist = $_.Artist; Album = $_.Folder; Type = $_.Type; Reason = $_.Reason } })

# ---------------------------------------------------------------- report
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Intake trim - $runId$(if ($DryRun) { ' (dry run)' })")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Quarantine: $quarantine")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Trimmed (staged releases quarantined)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Release | Type | Why |")
[void]$sb.AppendLine("|---|---|---|---|")
foreach ($t in $trimmed) { [void]$sb.AppendLine("| $($t.Artist) | $($t.Album) | $($t.Type) | $($t.Reason) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Superseded (library releases quarantined when their replacement is published)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Release | Type | Why |")
[void]$sb.AppendLine("|---|---|---|")
foreach ($s in $superseding) { [void]$sb.AppendLine("| $($s.path) | $($s.type) | $($s.reason) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Kept after a look")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Release | Type | Why |")
[void]$sb.AppendLine("|---|---|---|---|")
foreach ($k in $kept) { [void]$sb.AppendLine("| $($k.Artist) | $($k.Album) | $($k.Type) | $($k.Reason) |") }
if (-not $DryRun) { Write-UTF8 -Path (Join-Path $script:ReportsPath "trim-$runId.md") -Content $sb.ToString() }

Write-Host "Trim: $($trimmed.Count) staged release(s) quarantined, $($superseding.Count) library release(s) to supersede at publish, $($kept.Count) kept after a look"
[pscustomobject]@{ Trimmed = $trimmed.ToArray(); Superseding = $superseding; Kept = $kept }
