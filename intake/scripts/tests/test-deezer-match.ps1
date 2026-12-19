# test-deezer-match.ps1
# Test-DeezerAlbumMatch (lib/Deezer.ps1): Get-ArtistArtwork takes a Deezer artist photo only when that artist has
# one of our albums, so a band sharing a name with ours ("Sundown") doesn't give us its photo.
# Pure function test - no network, touches no files. Exit code 0 = pass.
. (Join-Path $PSScriptRoot '..\lib\Trim.ps1')
. (Join-Path $PSScriptRoot '..\lib\Deezer.ps1')

$cases = @(
    # local album folders                                    Deezer album titles                         match
    @(@('2022 Эйдолон', '2017 Pathfinder'),                    @('Эйдолон', 'Something Else'),              $true),
    @(@('2020 Šešėlių vedami'),                                @('Seseliu vedami'),                         $true),
    @(@('2009 My Winter Storm (Special Edition)'),             @('My Winter Storm'),                        $true),
    @(@('2016 Winter''s Gate'),                                @('Winters Gate (Deluxe)'),                  $true),
    @(@('1997 Design 19', '1999 Glimmer'),                     @('Some Other Band Album', 'Live in Tokyo'), $false),
    @(@('2005 Glimmer'),                                       @('Glamour'),                                $false),
    @(@(),                                                     @('Anything'),                               $false)
)

$fail = 0
foreach ($c in $cases) {
    $got = Test-DeezerAlbumMatch -Local $c[0] -Remote $c[1]
    $name = "$($c[0] -join ' | ') vs $($c[1] -join ' | ')"
    if ($got -eq $c[2]) { Write-Host "PASS  $name -> $got" }
    else { Write-Host "FAIL  $name -> $got, want $($c[2])" -ForegroundColor Red; $fail++ }
}
foreach ($t in @(@('2022 Эйдолон', 'эидолон'), @('2009 - My Winter Storm (Special Edition)', 'my winter storm'), @('Henkäys Ikuisuudesta', 'henkays ikuisuudesta'))) {
    $got = Get-LocalAlbumTitle $t[0]
    if ($got -ceq $t[1]) { Write-Host "PASS  title '$($t[0])' -> '$got'" }
    else { Write-Host "FAIL  title '$($t[0])' -> '$got', want '$($t[1])'" -ForegroundColor Red; $fail++ }
}
exit $fail
