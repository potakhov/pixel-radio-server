# test-split-artist-album.ps1
# Split-ArtistAlbumFolder: flat '<Artist> - <Album>' folders dropped at the top
# of the intake. Before it existed, such a folder was taken as the artist name, an
# empty bogus artist folder was created in the library and the album was never
# published. Pure function test - touches no files. Exit code 0 = pass.
if (-not $env:MUSIC_LIBRARY) { $env:MUSIC_LIBRARY = [IO.Path]::GetTempPath() }   # Common.ps1 needs one; nothing is written
. (Join-Path $PSScriptRoot '..\lib\Common.ps1')
. (Join-Path $PSScriptRoot '..\lib\Parsers.ps1')

$known = @('Insomnium','Dark Tranquillity','Dark the Suns','Dark Lunacy')
$cases = @(
    # folder name                              artist                album                   known
    @('Insomnium - Netherworlds (2026)',        'Insomnium',          'Netherworlds (2026)',  $true),
    @('insomnium - 2026 - Netherworlds',        'Insomnium',          '2026 - Netherworlds',  $true),
    @('Dark Tranquillity - Endtime Signals',    'Dark Tranquillity',  'Endtime Signals',      $true),
    @("Dark the Suns $([char]0x2013) All Ends", 'Dark the Suns',      'All Ends',             $true),
    @('New Band - Some Album - Deluxe',         'New Band',           'Some Album - Deluxe',  $false),
    @('2026 - Netherworlds',                    $null,                $null,                  $null),
    @('Netherworlds (2026)',                    $null,                $null,                  $null),
    @('Some-Album',                             $null,                $null,                  $null)
)

$fail = 0
foreach ($c in $cases) {
    $r = Split-ArtistAlbumFolder -FolderName $c[0] -KnownArtists $known
    $ok = if ($null -eq $c[1]) { $null -eq $r } else {
        $r -and $r.Artist -ceq $c[1] -and $r.Album -ceq $c[2] -and $r.Known -eq $c[3]
    }
    $got = if ($r) { "'$($r.Artist)' / '$($r.Album)' / known=$($r.Known)" } else { '$null' }
    if ($ok) { Write-Host "PASS  $($c[0]) -> $got" }
    else     { Write-Host "FAIL  $($c[0]) -> $got" -ForegroundColor Red; $fail++ }
}
if ($fail) { Write-Host "$fail case(s) failed" -ForegroundColor Red; exit 1 }
Write-Host 'all passed'
exit 0
