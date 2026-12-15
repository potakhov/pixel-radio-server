# Build-Catalog.ps1: read-only. Walks the library via Get-AlbumLeaves (handles nested
# groupings and multi-disc albums) and writes tracks.csv, summary.md and reports/catalog.md.
# The trim compares new music with tracks.csv; Update-Catalog.ps1 and
# Rebuild-Catalog.ps1 are the usual ways to run this.
[CmdletBinding()]
param(
    [switch]$NoProbe,
    # Reuse codec/bitrate/duration/genres from the existing tracks.csv for every
    # file whose path, size and last-write time are all unchanged. The tree is
    # still walked in full, so additions, deletions, renames and re-tags are
    # still detected - only the expensive per-file tag/probe read is skipped.
    [switch]$Incremental
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')

$ffprobeOk = -not $NoProbe -and (Get-Command ffprobe -ErrorAction SilentlyContinue)

# Try to load TagLibSharp for genre tag reading. Optional - falls back to no
# genres if unavailable.
$tagLibOk = $false
try { Import-TagLib; $tagLibOk = $true } catch { Write-Host "No genres: $_" -ForegroundColor Yellow }

function Get-GenresFromFile {
    param([string]$Path)
    if (-not $tagLibOk) { return '' }
    try {
        $f = [TagLib.File]::Create($Path)
        $g = if ($f.Tag.Genres) { $f.Tag.Genres } else { @() }
        $f.Dispose()
        # Split any value that contains separators (;, /, |, ,); trim and dedupe.
        $out = New-Object System.Collections.Generic.List[string]
        foreach ($raw in $g) {
            if ([string]::IsNullOrWhiteSpace($raw)) { continue }
            foreach ($part in ($raw -split '[;|/,]')) {
                $t = $part.Trim()
                if ($t -and $out -notcontains $t) { [void]$out.Add($t) }
            }
        }
        return ($out -join ';')
    } catch {
        return ''
    }
}

function Get-AudioMeta {
    param([string]$Path)
    if (-not $ffprobeOk) { return @{ codec=$null; bitrate=$null; duration=$null } }
    $json = & ffprobe -v error -print_format json -show_format -show_streams -select_streams a:0 -- "$Path" 2>$null
    if ($LASTEXITCODE -ne 0 -or -not $json) { return @{ codec=$null; bitrate=$null; duration=$null } }
    try {
        $o = $json | ConvertFrom-Json
        $codec   = $o.streams[0].codec_name
        $bitrate = if ($o.format.bit_rate) { [int]([int]$o.format.bit_rate / 1000) } else { $null }
        $dur     = if ($o.format.duration) { [math]::Round([double]$o.format.duration, 1) } else { $null }
        return @{ codec=$codec; bitrate=$bitrate; duration=$dur }
    } catch {
        return @{ codec=$null; bitrate=$null; duration=$null }
    }
}

function Get-DiscFromPath {
    param([string]$Path, [string]$AlbumRoot)
    $rel = $Path.Substring($AlbumRoot.Length).TrimStart('\', '/')
    if ($rel -match '^(?i)(?:CD|Disc|Диск)\s*(\d+|[IVX]+|One|Two|Three|Four|Five|Six)\b') {
        $tok = $Matches[1]
        if ($tok -match '^\d+$') { return [int]$tok }
        # Roman to int (limited)
        $romans = @{'I'=1;'II'=2;'III'=3;'IV'=4;'V'=5;'VI'=6}
        if ($romans.ContainsKey($tok.ToUpper())) { return $romans[$tok.ToUpper()] }
        $words  = @{'One'=1;'Two'=2;'Three'=3;'Four'=4;'Five'=5;'Six'=6}
        if ($words.ContainsKey($tok)) { return $words[$tok] }
    }
    return $null
}

function Parse-TrackName {
    param([string]$BaseName)
    if ($BaseName -match '^(\d+)[\s\.\-_]+(.+)$') {
        return @{ no=[int]$Matches[1]; title=$Matches[2].Trim() }
    }
    return @{ no=$null; title=$BaseName }
}

# --- Incremental cache -------------------------------------------------------
# Keyed by full_path (hashtable string keys are case-insensitive, which matches
# NTFS). A row is reusable when size_bytes AND mtime still match the file on
# disk. Rows written before the mtime column existed are adopted on a size match
# alone, once; they get stamped with a real mtime on this pass.
$cache = @{}
$reused = 0; $probed = 0; $adopted = 0
if ($Incremental) {
    $prevCsv = Join-Path $script:CatalogPath 'tracks.csv'
    if (Test-Path -LiteralPath $prevCsv) {
        foreach ($r in (Import-Csv -LiteralPath $prevCsv)) {
            if ($r.full_path) { $cache[$r.full_path] = $r }
        }
        Write-Host "Incremental: loaded $($cache.Count) cached rows from tracks.csv"
    } else {
        Write-Host "Incremental: no existing tracks.csv - falling back to a full read"
    }
}

function Get-CachedRow {
    param([System.IO.FileInfo]$File, [string]$Mtime)
    if (-not $Incremental) { return $null }
    $c = $cache[(ConvertTo-CatalogPath -Path $File.FullName)]
    if (-not $c) { return $null }
    if ([string]$c.size_bytes -ne [string]$File.Length) { return $null }
    $hasMtime = $c.PSObject.Properties['mtime'] -and -not [string]::IsNullOrWhiteSpace($c.mtime)
    if ($hasMtime) {
        if ($c.mtime -ne $Mtime) { return $null }
    } else {
        $script:adopted++
    }
    return $c
}

$rows = New-Object System.Collections.Generic.List[object]
$artists = Get-ArtistFolders | Sort-Object Name

foreach ($a in $artists) {
    Write-Host "Cataloging: $($a.Name)"
    foreach ($leaf in (Get-AlbumLeaves -ArtistDir $a)) {
        $parsed = Parse-AlbumFolder -FolderName $leaf.LeafName -ArtistName $a.Name
        $parentGrouping = ''
        if ($leaf.GroupingStack.Count -gt 0) { $parentGrouping = $leaf.GroupingStack[-1] }
        $kind = Classify-AlbumKind -FolderName $leaf.LeafName -ParentGrouping $parentGrouping
        $albumPath = ConvertTo-CatalogPath -Path $leaf.LeafPath -Relative

        $audio = Get-AudioFiles -Path $leaf.LeafPath
        foreach ($f in $audio) {
            $disc = Get-DiscFromPath -Path $f.FullName -AlbumRoot $leaf.LeafPath
            $tn = Parse-TrackName -BaseName ([IO.Path]::GetFileNameWithoutExtension($f.Name))
            $mtime = $f.LastWriteTimeUtc.ToString('o')
            $hit = Get-CachedRow -File $f -Mtime $mtime
            if ($hit) {
                # Cheap, path-derived fields are always recomputed below; only the
                # values that cost a file open come from the cache.
                $meta = @{
                    codec    = $hit.codec
                    bitrate  = if ([string]::IsNullOrWhiteSpace($hit.bitrate_kbps))  { $null } else { [int]$hit.bitrate_kbps }
                    duration = if ([string]::IsNullOrWhiteSpace($hit.duration_sec)) { $null } else { [double]$hit.duration_sec }
                }
                $genres = $hit.genres
                $reused++
            } else {
                $meta   = Get-AudioMeta -Path $f.FullName
                $genres = Get-GenresFromFile -Path $f.FullName
                $probed++
            }
            $rows.Add([pscustomobject]@{
                artist         = $a.Name
                album_path     = $albumPath
                album_year     = $parsed.Year
                album_name     = $parsed.Name
                album_kind     = $kind
                disc           = $disc
                track_no       = $tn.no
                title          = $tn.title
                codec          = if ($meta.codec) { $meta.codec } else { $f.Extension.TrimStart('.').ToLowerInvariant() }
                bitrate_kbps   = $meta.bitrate
                duration_sec   = $meta.duration
                size_bytes     = $f.Length
                genres         = $genres
                mtime          = $mtime
                full_path      = ConvertTo-CatalogPath -Path $f.FullName
            })
        }
    }
}

# --- Write tracks.csv ---
$csvPath = Join-Path $script:CatalogPath 'tracks.csv'
[void][IO.Directory]::CreateDirectory($script:CatalogPath)   # a new library: Export-Csv makes no folders
$rows | Export-Csv -LiteralPath $csvPath -NoTypeInformation -Encoding utf8
Write-Host "Wrote $csvPath ($($rows.Count) rows)"
if ($Incremental) {
    Write-Host "Incremental: $reused rows reused from cache, $probed read from disk" -ForegroundColor Green
    if ($adopted -gt 0) {
        Write-Host "  ($adopted pre-mtime rows adopted on a size match; they now carry an mtime)" -ForegroundColor DarkGray
    }
}

# --- Write summary.md ---
$totalGB = [math]::Round((($rows | Measure-Object size_bytes -Sum).Sum / 1GB), 2)
$byCodec = $rows | Group-Object codec | Sort-Object Count -Descending
$bigAlbums = $rows | Group-Object artist,album_path | ForEach-Object {
    $g = $_; $sz = ($g.Group | Measure-Object size_bytes -Sum).Sum
    [pscustomobject]@{ Key=$g.Name; Size=$sz; Count=$g.Count }
} | Sort-Object Size -Descending | Select-Object -First 25

$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Music library summary")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Artists: $($artists.Count)")
[void]$sb.AppendLine("- Albums:  $((($rows | Select-Object artist,album_path -Unique).Count))")
[void]$sb.AppendLine("- Tracks:  $($rows.Count)")
[void]$sb.AppendLine("- Total:   $totalGB GB")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## By codec")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Codec | Count | GB |")
[void]$sb.AppendLine("|---|---:|---:|")
foreach ($g in $byCodec) {
    $gb = [math]::Round((($g.Group | Measure-Object size_bytes -Sum).Sum / 1GB), 2)
    [void]$sb.AppendLine("| $($g.Name) | $($g.Count) | $gb |")
}
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Top 25 biggest albums")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Album path | Tracks | GB |")
[void]$sb.AppendLine("|---|---|---:|---:|")
foreach ($a in $bigAlbums) {
    $parts = $a.Key -split ', '
    $gb = [math]::Round(($a.Size / 1GB), 2)
    [void]$sb.AppendLine("| $($parts[0]) | $($parts[1]) | $($a.Count) | $gb |")
}
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Genres")
[void]$sb.AppendLine("")
# Tally genre tags. Group case-insensitively but keep the most-common casing.
$genreCount = @{}
$genreCasing = @{}
foreach ($r in $rows) {
    if ([string]::IsNullOrWhiteSpace($r.genres)) { continue }
    foreach ($g in ($r.genres -split ';')) {
        $t = $g.Trim()
        if (-not $t) { continue }
        $k = $t.ToLowerInvariant()
        if (-not $genreCount.ContainsKey($k)) { $genreCount[$k] = 0; $genreCasing[$k] = @{} }
        $genreCount[$k]++
        if (-not $genreCasing[$k].ContainsKey($t)) { $genreCasing[$k][$t] = 0 }
        $genreCasing[$k][$t]++
    }
}
$totalTagged = ($rows | Where-Object { -not [string]::IsNullOrWhiteSpace($_.genres) }).Count
$genreTotal = ($genreCount.Values | Measure-Object -Sum).Sum
$genreList = $genreCount.Keys | ForEach-Object {
    $k = $_
    # Display name = most-frequent casing
    $disp = ($genreCasing[$k].GetEnumerator() | Sort-Object Value -Descending | Select-Object -First 1).Key
    [pscustomobject]@{ Key=$k; Display=$disp; Count=$genreCount[$k] }
} | Sort-Object Count -Descending

[void]$sb.AppendLine("$($genreList.Count) distinct genres across $totalTagged tagged tracks ($genreTotal total tag occurrences; tracks may carry multiple genres).")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("### Top 25")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Rank | Genre | Tracks | Share |")
[void]$sb.AppendLine("|---:|---|---:|---:|")
$rank = 0
foreach ($g in ($genreList | Select-Object -First 25)) {
    $rank++
    $pct = if ($totalTagged) { [math]::Round(($g.Count / $totalTagged) * 100, 1) } else { 0 }
    [void]$sb.AppendLine("| $rank | $($g.Display) | $($g.Count) | $pct% |")
}
[void]$sb.AppendLine("")
[void]$sb.AppendLine("### Genre cloud")
[void]$sb.AppendLine("")
# Tiered emphasis: top decile = **bold + uppercase**, 1-10% = **bold**,
# 0.5-1% = normal, <0.5% = *italic*. Sorted alphabetically inside the cloud.
$cloudParts = New-Object System.Collections.Generic.List[string]
$maxCount = ($genreList | Select-Object -First 1).Count
if (-not $maxCount) { $maxCount = 1 }
foreach ($g in ($genreList | Sort-Object Display)) {
    $share = if ($totalTagged) { ($g.Count / $totalTagged) } else { 0 }
    $rel   = $g.Count / $maxCount
    $name  = $g.Display
    $piece = if ($rel -ge 0.6) {
        "**$($name.ToUpperInvariant())**"
    } elseif ($share -ge 0.05) {
        "**$name**"
    } elseif ($share -ge 0.01) {
        "$name"
    } else {
        "*$name*"
    }
    [void]$cloudParts.Add("$piece ($($g.Count))")
}
[void]$sb.AppendLine(($cloudParts -join ' &middot; '))
[void]$sb.AppendLine("")

[void]$sb.AppendLine("## Per artist")
[void]$sb.AppendLine("")
foreach ($a in $artists) {
    $arows = $rows | Where-Object { $_.artist -eq $a.Name }
    if (-not $arows) { continue }
    [void]$sb.AppendLine("### $($a.Name)")
    [void]$sb.AppendLine("")
    [void]$sb.AppendLine("| Year | Album | Kind | Tracks | GB |")
    [void]$sb.AppendLine("|---:|---|---|---:|---:|")
    $albs = $arows | Group-Object album_path
    foreach ($g in $albs) {
        $first = $g.Group[0]
        $sz = [math]::Round((($g.Group | Measure-Object size_bytes -Sum).Sum / 1GB), 2)
        $y = if ($null -ne $first.album_year -and "$($first.album_year)" -ne '') { $first.album_year } else { '—' }
        [void]$sb.AppendLine("| $y | $($first.album_name) | $($first.album_kind) | $($g.Count) | $sz |")
    }
    [void]$sb.AppendLine("")
}
Write-UTF8 -Path (Join-Path $script:CatalogPath 'summary.md') -Content $sb.ToString()
Write-Host "Wrote $(Join-Path $script:CatalogPath 'summary.md')"

# --- Brief report ---
$rb = [System.Text.StringBuilder]::new()
[void]$rb.AppendLine("# Catalog overview")
[void]$rb.AppendLine("")
[void]$rb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$rb.AppendLine("")
[void]$rb.AppendLine("- Artists: $($artists.Count)")
[void]$rb.AppendLine("- Tracks: $($rows.Count)")
[void]$rb.AppendLine("- Total: $totalGB GB")
[void]$rb.AppendLine("")
[void]$rb.AppendLine("ffprobe used: $ffprobeOk")
[void]$rb.AppendLine("Mode: $(if ($Incremental) { "incremental ($reused reused, $probed read from disk)" } else { 'full read' })")
[void]$rb.AppendLine("")
[void]$rb.AppendLine("Full track table: ../tracks.csv")
[void]$rb.AppendLine("Per-artist rollup: ../summary.md")
Write-UTF8 -Path (Join-Path $script:ReportsPath 'catalog.md') -Content $rb.ToString()
Write-Host "Wrote $(Join-Path $script:ReportsPath 'catalog.md')"
