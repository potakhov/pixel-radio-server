# Update-Catalog.ps1: rebuild tracks.csv (Build-Catalog.ps1) and report what changed
# since the tracks.before.csv snapshot (reports/catalog-update.md).
[CmdletBinding()]
param(
    # Reuse cached tag reads for unchanged files (see Build-Catalog.ps1).
    # Cuts an ~8 min pass over ~10k tracks down to a ~20 s tree walk.
    [switch]$Incremental,
    # Also read bitrate/duration/codec via ffprobe. Off by default, so those
    # columns stay empty.
    [switch]$Probe
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')

$beforePath = Join-Path $script:CatalogPath 'tracks.before.csv'
if (-not (Test-Path -LiteralPath $beforePath)) {
    # No snapshot (no catalog yet): an empty one, so the delta reads as "everything is new".
    Write-UTF8 -Path $beforePath -Content '"artist","album_path","album_year","album_name","album_kind","disc","track_no","title","codec","bitrate_kbps","duration_sec","size_bytes","genres","mtime","full_path"'
}

& (Join-Path $PSScriptRoot 'Build-Catalog.ps1') -NoProbe:(-not $Probe) -Incremental:$Incremental

$before = Import-Csv -LiteralPath $beforePath
$after  = Import-Csv -LiteralPath (Join-Path $script:CatalogPath 'tracks.csv')

$beforeBytes = ($before | ForEach-Object { [int64]$_.size_bytes } | Measure-Object -Sum).Sum
$afterBytes  = ($after  | ForEach-Object { [int64]$_.size_bytes } | Measure-Object -Sum).Sum
$savedGB     = [math]::Round(($beforeBytes - $afterBytes)/1GB, 2)
$savedPct    = if ($beforeBytes) { [math]::Round((($beforeBytes - $afterBytes) / $beforeBytes) * 100, 1) } else { 0 }

function Get-CodecBreakdown {
    param($rows)
    $rows | Group-Object codec | ForEach-Object {
        $g = $_; $sz = ($g.Group | ForEach-Object { [int64]$_.size_bytes } | Measure-Object -Sum).Sum
        [pscustomobject]@{ codec=$g.Name; count=$g.Count; gb=[math]::Round($sz/1GB,2) }
    } | Sort-Object codec
}
$cbBefore = Get-CodecBreakdown $before
$cbAfter  = Get-CodecBreakdown $after

$beforeAlbums = $before | Group-Object artist | ForEach-Object {
    [pscustomobject]@{ artist=$_.Name; albums=($_.Group | Select-Object album_path -Unique).Count }
}
$afterAlbums  = $after | Group-Object artist | ForEach-Object {
    [pscustomobject]@{ artist=$_.Name; albums=($_.Group | Select-Object album_path -Unique).Count }
}
$artistDelta = $beforeAlbums | ForEach-Object {
    $b = $_; $a = $afterAlbums | Where-Object artist -eq $b.artist
    $afterCount = if ($a) { $a.albums } else { 0 }
    [pscustomobject]@{ artist=$b.artist; before=$b.albums; after=$afterCount; delta=($afterCount - $b.albums) }
} | Where-Object { $_.delta -ne 0 } | Sort-Object delta

$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Catalog update")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Metric | Before | After |")
[void]$sb.AppendLine("|---|---:|---:|")
[void]$sb.AppendLine("| Tracks | $($before.Count) | $($after.Count) |")
[void]$sb.AppendLine("| Albums | $((($before | Select-Object artist,album_path -Unique).Count)) | $((($after | Select-Object artist,album_path -Unique).Count)) |")
[void]$sb.AppendLine("| Artists | $((($before.artist | Sort-Object -Unique).Count)) | $((($after.artist | Sort-Object -Unique).Count)) |")
[void]$sb.AppendLine("| GB | $([math]::Round($beforeBytes/1GB,2)) | $([math]::Round($afterBytes/1GB,2)) |")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("**Change: $(-$savedGB) GB ($(-$savedPct)%)**  (anything quarantined still takes space until you empty .quarantine)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Codec breakdown")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Before:")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| codec | count | GB |")
[void]$sb.AppendLine("|---|---:|---:|")
foreach ($r in $cbBefore) { [void]$sb.AppendLine("| $($r.codec) | $($r.count) | $($r.gb) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("After:")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| codec | count | GB |")
[void]$sb.AppendLine("|---|---:|---:|")
foreach ($r in $cbAfter) { [void]$sb.AppendLine("| $($r.codec) | $($r.count) | $($r.gb) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Artists whose album count changed")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | Before | After | Δ |")
[void]$sb.AppendLine("|---|---:|---:|---:|")
foreach ($d in $artistDelta) { [void]$sb.AppendLine("| $($d.artist) | $($d.before) | $($d.after) | $($d.delta) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Replaced lossless originals, trimmed releases and stray artwork wait in $($script:QuarantinePath) until you delete them.")

Write-UTF8 -Path (Join-Path $script:ReportsPath 'catalog-update.md') -Content $sb.ToString()
Write-Host "Wrote catalog-update.md ($($after.Count) tracks)"
