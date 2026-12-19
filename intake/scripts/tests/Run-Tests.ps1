# Run-Tests.ps1: every intake test. Pester 5 for lib/*.Tests.ps1, then each test-*.ps1
# (exit code 0 = pass). test-tags.ps1 needs ffmpeg and TagLibSharp (Get-TagLib.ps1).
$ErrorActionPreference = 'Stop'
$scripts = Split-Path -Parent $PSScriptRoot
$failed = 0

$pester = Invoke-Pester -Path (Join-Path $scripts 'lib') -PassThru -Output Detailed
$failed += $pester.FailedCount

foreach ($t in Get-ChildItem -LiteralPath $PSScriptRoot -Filter 'test-*.ps1' | Sort-Object Name) {
    Write-Host "`n=== $($t.Name)"
    & pwsh -NoProfile -File $t.FullName
    if ($LASTEXITCODE -ne 0) { Write-Host "FAILED: $($t.Name) (exit $LASTEXITCODE)" -ForegroundColor Red; $failed++ }
}
if ($failed) { Write-Host "`n$failed failure(s)" -ForegroundColor Red; exit 1 }
Write-Host "`nAll intake tests passed."
