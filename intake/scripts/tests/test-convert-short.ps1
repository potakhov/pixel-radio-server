# test-convert-short.ps1: Convert-Lossless.ps1 converts a 2-second FLAC (a tiny MP3) and moves the original to
# quarantine; it used to reject any MP3 under 32 KB. Needs ffmpeg. Exit code 0 = pass.
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) "intake-convert-test-$PID"
$album = Join-Path $root 'Band/2020 Album'
New-Item -ItemType Directory -Path $album -Force | Out-Null
$env:MUSIC_LIBRARY = $root
try {
    & ffmpeg -hide_banner -nostdin -loglevel error -y -f lavfi -i 'sine=frequency=440:duration=2' -c:a flac (Join-Path $album '01 - Intro.flac')
    & (Join-Path $PSScriptRoot '..\Convert-Lossless.ps1') *>&1 | Out-Null
    $mp3 = Join-Path $album '01 - Intro.mp3'
    $q = Join-Path $root '.quarantine/replaced-lossless/Band/2020 Album/01 - Intro.flac'
    if (-not (Test-Path -LiteralPath $mp3)) { Write-Host 'FAIL: no MP3'; exit 1 }
    if (Test-Path -LiteralPath (Join-Path $album '01 - Intro.flac')) { Write-Host 'FAIL: the FLAC is still in the album'; exit 1 }
    if (-not (Test-Path -LiteralPath $q)) { Write-Host 'FAIL: the FLAC is not in quarantine'; exit 1 }
    Write-Host "PASS: a $((Get-Item -LiteralPath $mp3).Length)-byte MP3 from a 2-second FLAC"
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}
exit 0
