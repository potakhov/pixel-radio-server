# Rebuild-Catalog.ps1: a full, cache-free catalog of the library (tracks.csv),
# with a report of what changed (reports/catalog-update.md).
#
# The intake pipeline re-catalogs incrementally: it reuses the cached tag read
# for every file whose path, size and last-write time are unchanged. That is
# correct for anything the pipeline itself touched, but it cannot see a change
# that leaves those three identical - e.g. a tag editor that restores the
# original timestamp, or a restored-from-backup file. Run this when the tree was
# changed outside the pipeline and you want the catalog rebuilt from the files
# themselves.
#
# Cost: ~8 minutes for ~10k tracks (one TagLib open per file), versus ~20 s for
# the incremental path (a 25x difference). The first catalog of a library is
# built this way too: run it once before the first intake, so the trim can
# compare new music with what you already have.
[CmdletBinding()]
param(
    # Read bitrate/duration/codec via ffprobe as well. Much slower again; the
    # pipeline leaves those columns empty.
    [switch]$Probe
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')

$tracksCsv = Join-Path $script:CatalogPath 'tracks.csv'
$beforeCsv = Join-Path $script:CatalogPath 'tracks.before.csv'

if (Test-Path -LiteralPath $tracksCsv) {
    Copy-Item -LiteralPath $tracksCsv -Destination $beforeCsv -Force
    Write-Host "Snapshot: tracks.csv -> tracks.before.csv (delta baseline)"
} else {
    Write-Host "No tracks.csv yet - building the catalog from scratch." -ForegroundColor Yellow
    Remove-Item -LiteralPath $beforeCsv -ErrorAction SilentlyContinue
}

Write-Host ""
Write-Host "=== Full re-catalog (no cache$(if ($Probe) { ', ffprobe on' } else { '' })) ==="
$sw = [System.Diagnostics.Stopwatch]::StartNew()

& (Join-Path $PSScriptRoot 'Update-Catalog.ps1') -Probe:$Probe

$sw.Stop()
Write-Host ""
Write-Host "=== Rebuild complete in $([math]::Round($sw.Elapsed.TotalMinutes,1)) min ==="
Write-Host "  Catalog:  $(Join-Path $script:CatalogPath 'tracks.csv')"
Write-Host "  Summary:  $(Join-Path $script:CatalogPath 'summary.md')"
Write-Host "  Changes:  $(Join-Path $script:ReportsPath 'catalog-update.md')"

Add-HistoryLine -Source 'Rebuild-Catalog' -Note "full re-catalog (cache-free) in $([math]::Round($sw.Elapsed.TotalMinutes,1)) min"
