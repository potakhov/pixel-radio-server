# Pester 5.x tests. Run with: Invoke-Pester ./lib/Trim.Tests.ps1 (from intake/scripts)
# Trim-Intake.ps1 end to end: see tests/README.md (a throwaway library via MUSIC_LIBRARY).
BeforeAll {
    . (Join-Path $PSScriptRoot 'Trim.ps1')
}

Describe 'ConvertTo-FoldedText' {
    It 'drops apostrophes (straight and typographic) and accents' {
        ConvertTo-FoldedText "Ciarán's Well" | Should -Be 'ciarans well'
        ConvertTo-FoldedText ("Don" + [char]0x2019 + "t Stop") | Should -Be 'dont stop'
    }
    It 'folds ß like Python casefold' {
        ConvertTo-FoldedText 'Weiße Nächte' | Should -Be 'weisse nachte'
    }
    It 'keeps Cyrillic, with ё as е' {
        ConvertTo-FoldedText 'Ещё Раз' | Should -Be 'еще раз'
    }
}

Describe 'Get-SongKey' {
    It 'a version tag that is not a new recording is neutral' {
        (Get-SongKey 'Serein (2021 Remaster)').Key | Should -Be 'serein|studio'
        (Get-SongKey 'Pinball Map (Bonus Track)').Key | Should -Be 'pinball map|studio'
        (Get-SongKey 'Holiday (Radio Edit)').Key | Should -Be 'holiday|studio'
    }
    It 'live, demo, instrumental and remix are their own recordings' {
        (Get-SongKey 'Pinball Map (Live) (Bonus Track)').Key | Should -Be 'pinball map|live'
        (Get-SongKey 'Scorn - Demo Version').Key | Should -Be 'scorn|demo'
        (Get-SongKey 'Takeover (Instrumental)').Key | Should -Be 'takeover|instrumental'
        (Get-SongKey 'Eiszeit (Dub Mix)').Key | Should -Be 'eiszeit|remix'
    }
    It 'a subtitle is part of the name' {
        (Get-SongKey 'Good Riddance (Time Of Your Life)').Key | Should -Be 'good riddance [time of your life]|studio'
    }
    It 'part numbers are not subtitles' {
        (Get-SongKey "Daruma's Eyes (Pt. 2)").Key | Should -Be 'darumas eyes|studio'
    }
    It 'the album class applies when the title has none' {
        (Get-SongKey 'Takeover' -AlbumClass 'instrumental').Key | Should -Be 'takeover|instrumental'
    }
}

Describe 'Get-ReleaseType' {
    It 'classifies by name and catalog kind' {
        Get-ReleaseType 'Live At Sibelius Hall' 'Album' | Should -Be 'live'
        Get-ReleaseType 'Tokyo Warhearts (Live)' 'Live' | Should -Be 'live'
        Get-ReleaseType 'Best Of (Compilation)' 'Album' | Should -Be 'compilation'
        Get-ReleaseType 'Catch 22 (Promo)' 'Album' | Should -Be 'demo'
        Get-ReleaseType 'Longview (Single)' 'Single' | Should -Be 'single'
        Get-ReleaseType 'Trigger (EP)' 'EP' | Should -Be 'ep'
        Get-ReleaseType 'Clayman (20th Anniversary Edition)' 'Album' | Should -Be 'album'
    }
}

Describe 'Get-EditionBase' {
    It 'every edition and disc part of an album shares one base' {
        Get-EditionBase 'Clayman (20th Anniversary Edition)' | Should -Be 'clayman'
        Get-EditionBase 'The Last Stand (Japanese Edition) (CD2)' | Should -Be 'the last stand'
        Get-EditionName 'The Last Stand (Japanese Edition) (CD2)' | Should -Be 'The Last Stand (Japanese Edition)'
    }
}

Describe 'Get-TitleSimilarity' {
    It 'matches difflib.SequenceMatcher ratios' {
        [math]::Round((Get-TitleSimilarity 'boulevard of broken dreams' 'boulevard of broken dream'), 4) | Should -Be 0.9804
        [math]::Round((Get-TitleSimilarity 'the kill' 'the killing'), 4) | Should -Be 0.8421
        [math]::Round((Get-TitleSimilarity 'good riddance time of your life' 'time of your life good riddance'), 4) | Should -Be 0.5484
        Get-TitleSimilarity 'abc' 'xyz' | Should -Be 0
    }
}

Describe 'Test-SameSong' {
    BeforeAll {
        $len = @{ a = 200; b = 201; c = 260 }
        $dur = { param($t) $len[$t.Path] }
    }
    It 'near-identical title, same class and length: same song' {
        $t = [pscustomobject]@{ Base = 'anteroom of death'; Cls = 'studio'; Path = 'a' }
        $u = [pscustomobject]@{ Base = 'anteroom of deth'; Cls = 'studio'; Path = 'b' }
        Test-SameSong $t $u $dur | Should -BeTrue
    }
    It 'different length: different recording' {
        $t = [pscustomobject]@{ Base = 'anteroom of death'; Cls = 'studio'; Path = 'a' }
        $u = [pscustomobject]@{ Base = 'anteroom of deth'; Cls = 'studio'; Path = 'c' }
        Test-SameSong $t $u $dur | Should -BeFalse
    }
    It 'different class: different recording' {
        $t = [pscustomobject]@{ Base = 'serein'; Cls = 'studio'; Path = 'a' }
        $u = [pscustomobject]@{ Base = 'serein'; Cls = 'live'; Path = 'b' }
        Test-SameSong $t $u $dur | Should -BeFalse
    }
}
