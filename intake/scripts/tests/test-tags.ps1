# test-tags.ps1: Normalize-Tags.ps1 against a throwaway library (needs ffmpeg and TagLibSharp).
#
#   - a file it rewrites keeps no ID3v1 tag: TagLib synthesizes an in-memory ID3v1 tag, so an
#     unguarded Save() re-added the tag the script had just stripped, and a pass that wrote
#     files could never report Changed=0;
#   - a file with a real ID3v1 tag on disk has it stripped and counted;
#   - the pass after a write changes nothing.
# Exit code 0 = pass.
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) "intake-tags-test-$PID"
$album = Join-Path $root 'Test Artist/1999 Test Album'
New-Item -ItemType Directory -Path $album -Force | Out-Null
$env:MUSIC_LIBRARY = $root
$env:INTAKE_CATALOG = Join-Path $root '.catalog'
. (Join-Path $PSScriptRoot '..\lib\Common.ps1')
Import-TagLib
$normalize = Join-Path $PSScriptRoot '..\Normalize-Tags.ps1'

function Test-HasId3v1([string]$Path) {
    $fs = [IO.File]::OpenRead($Path)
    try { $fs.Seek(-128, [IO.SeekOrigin]::End) | Out-Null; $b = [byte[]]::new(3); $fs.Read($b, 0, 3) | Out-Null
          return [Text.Encoding]::ASCII.GetString($b) -eq 'TAG' } finally { $fs.Dispose() }
}
function Get-Changed([string]$Out) { if ($Out -match '(?m)^\s*Changed:\s*(\d+)') { [int]$Matches[1] } else { -1 } }

$fail = 0
try {
    $one = Join-Path $album '01 - Track One.mp3'
    $two = Join-Path $album '02 - Track Two.mp3'
    & ffmpeg -hide_banner -nostdin -loglevel error -y -f lavfi -i 'sine=frequency=440:duration=2' -c:a libmp3lame -q:a 9 $one
    Copy-Item -LiteralPath $one -Destination $two
    & ffmpeg -hide_banner -nostdin -loglevel error -y -f lavfi -i 'color=c=navy:s=300x300' -frames:v 1 (Join-Path $album 'cover.jpg')

    # Track one needs a rewrite and has no ID3v1; track two carries a real ID3v1 tag.
    $t = [TagLib.File]::Create($one); $t.Tag.Album = 'WRONG'; $t.RemoveTags([TagLib.TagTypes]::Id3v1); $t.Save(); $t.Dispose()
    $t = [TagLib.File]::Create($two); $v1 = $t.GetTag([TagLib.TagTypes]::Id3v1, $true); $v1.Title = 'Legacy'; $v1.Album = 'Legacy'; $t.Save(); $t.Dispose()
    if ((Test-HasId3v1 $one) -or -not (Test-HasId3v1 $two)) { Write-Host 'SETUP-FAIL: fixture tags'; exit 2 }

    $out = & $normalize -Artist 'Test Artist' *>&1 | Out-String
    $t = [TagLib.File]::Create($one); $albumNow = $t.Tag.Album; $t.Dispose()
    if ($albumNow -ne 'Test Album') { Write-Host "FAIL: album not rewritten ('$albumNow')"; $fail++ }
    if (Test-HasId3v1 $one) { Write-Host 'FAIL: a rewritten file got an ID3v1 tag'; $fail++ }
    if (Test-HasId3v1 $two) { Write-Host 'FAIL: a real ID3v1 tag was not stripped'; $fail++ }
    $report = Get-Content -LiteralPath (Join-Path $env:INTAKE_CATALOG 'reports/tags.md') -Raw
    if ($report -notmatch 'ID3v1 stripped:\s*1\b') { Write-Host 'FAIL: the strip was not counted'; $fail++ }

    $again = Get-Changed (& $normalize -Artist 'Test Artist' -DryRun *>&1 | Out-String)
    if ($again -ne 0) { Write-Host "FAIL: the second pass wants to change $again file(s)"; $fail++ }
    $t = [TagLib.File]::Create($two); $kept = $t.Tag.Title; $t.Dispose()
    if ($kept -ne 'Legacy') { Write-Host "FAIL: the ID3v1-only title was lost ('$kept')"; $fail++ }
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}
if ($fail) { exit 1 }
Write-Host 'PASS: tags rewritten without ID3v1, a real ID3v1 stripped and counted, second pass clean'
exit 0
