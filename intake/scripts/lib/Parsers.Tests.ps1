# Pester 5.x tests. Run with: Invoke-Pester ./lib/Parsers.Tests.ps1 (from intake/scripts)
BeforeAll {
    . (Join-Path $PSScriptRoot 'Parsers.ps1')
}

Describe 'Parse-AlbumFolder' {

    It 'rule 3: standard "YYYY - Name"' {
        $r = Parse-AlbumFolder -FolderName '1998 - Once Sent From The Golden Hall' -ArtistName 'Amon Amarth'
        $r.Year   | Should -Be 1998
        $r.Name   | Should -Be 'Once Sent From The Golden Hall'
        $r.Rule   | Should -Be 3
        $r.Matched| Should -BeTrue
    }

    It 'rule 3: edition suffix preserved in raw name' {
        $r = Parse-AlbumFolder -FolderName '1999 - The Avenger (Limited Edition)' -ArtistName 'Amon Amarth'
        $r.Year | Should -Be 1999
        $r.Name | Should -Be 'The Avenger (Limited Edition)'
    }

    It 'rule 4: already-target "YYYY Name" (Pink Floyd)' {
        $r = Parse-AlbumFolder -FolderName '1973 The Dark Side Of The Moon' -ArtistName 'Pink Floyd'
        $r.Year | Should -Be 1973
        $r.Name | Should -Be 'The Dark Side Of The Moon'
        $r.Rule | Should -Be 4
    }

    It 'rule 2: bracketed year (Amatory)' {
        $r = Parse-AlbumFolder -FolderName '[2008] - VII' -ArtistName 'Amatory'
        $r.Year | Should -Be 2008
        $r.Name | Should -Be 'VII'
        $r.Rule | Should -Be 2
    }

    It 'rule 1: reissue "YYYY (YYYY) - Name" picks original year' {
        $r = Parse-AlbumFolder -FolderName '2000 (2021) - Mother Earth (Digital Edition)' -ArtistName 'Within Temptation'
        $r.Year | Should -Be 2000
        $r.Name | Should -Be 'Mother Earth (Digital Edition)'
        $r.Rule | Should -Be 1
    }

    It 'rule 5: "Artist - YYYY - Name" only when artist matches' {
        $r = Parse-AlbumFolder -FolderName 'Evanescence - 2003 - Fallen' -ArtistName 'Evanescence'
        $r.Year | Should -Be 2003
        $r.Name | Should -Be 'Fallen'
        $r.Rule | Should -Be 5
    }

    It 'rule 5: side-project prefix does NOT match (Draconian/Shadowgarden)' {
        $r = Parse-AlbumFolder -FolderName 'Shadowgarden 2010 - Ashen (Restored)' -ArtistName 'Draconian'
        $r.Matched | Should -BeFalse
    }

    It 'rule 6: "Artist - Name (YYYY)" only when artist matches' {
        $r = Parse-AlbumFolder -FolderName 'Jedi Mind Tricks - The Bridge and the Abyss (2018)' -ArtistName 'Jedi Mind Tricks'
        $r.Year | Should -Be 2018
        $r.Name | Should -Be 'The Bridge and the Abyss'
        $r.Rule | Should -Be 6
    }

    It 'rule 7: numbered NN. Name (YYYY) - Infected Rain intake shape' {
        $r = Parse-AlbumFolder -FolderName '01. Asylum (2011)' -ArtistName 'Infected Rain'
        $r.Year | Should -Be 2011
        $r.Name | Should -Be 'Asylum'
        $r.Rule | Should -Be 7
    }

    It 'rule 7: numeric album title survives the index strip' {
        $r = Parse-AlbumFolder -FolderName '03. 86 (2017)' -ArtistName 'Infected Rain'
        $r.Year | Should -Be 2017
        $r.Name | Should -Be '86'
    }

    It 'rule 7: bare Name (YYYY) with no index' {
        $r = Parse-AlbumFolder -FolderName 'Endorphin (2019)' -ArtistName 'Infected Rain'
        $r.Year | Should -Be 2019
        $r.Name | Should -Be 'Endorphin'
        $r.Rule | Should -Be 7
    }

    It 'rule 7: trailing edition group is kept on the name' {
        $r = Parse-AlbumFolder -FolderName '06. Time (2024) (Deluxe)' -ArtistName 'Infected Rain'
        $r.Year | Should -Be 2024
        $r.Name | Should -Be 'Time (Deluxe)'
    }

    It 'rule 7: does not hijack rule 6 when the artist prefix matches' {
        $r = Parse-AlbumFolder -FolderName 'Jedi Mind Tricks - The Bridge and the Abyss (2018)' -ArtistName 'Jedi Mind Tricks'
        $r.Rule | Should -Be 6
    }

    It 'rule 7: non-year parenthetical stays unparsable (Draconian side project)' {
        $r = Parse-AlbumFolder -FolderName 'Shadowgarden 2010 - Ashen (Restored)' -ArtistName 'Draconian'
        $r.Matched | Should -BeFalse
    }

    It 'rule 8: unparsable folder returns Matched=false' {
        $r = Parse-AlbumFolder -FolderName 'Is This The Life We Really Want' -ArtistName 'Roger Waters'
        $r.Matched | Should -BeFalse
        $r.Year    | Should -Be $null
    }

    It 'rule 8: Ministry P&C format is unparsable' {
        $r = Parse-AlbumFolder -FolderName 'P&C 1992 - Psalm 69 [Warner Music, Japan, WPCP-4566]' -ArtistName 'Ministry'
        $r.Matched | Should -BeFalse
    }
}

Describe 'Normalize-EditionSuffix' {

    It 'square brackets become parens' {
        Normalize-EditionSuffix 'Herzeleid [restored]' | Should -Be 'Herzeleid (Restored)'
    }

    It 'title-cases edition words' {
        Normalize-EditionSuffix 'The Avenger (limited edition)' | Should -Be 'The Avenger (Limited Edition)'
    }

    It 'connector words stay lowercase except first' {
        Normalize-EditionSuffix 'Album (the best of)' | Should -Be 'Album (The Best of)'
    }

    It 'multi-suffix preserved in order' {
        Normalize-EditionSuffix '6 [XV Anniversary x Deluxe Edition]' | Should -Be '6 (XV Anniversary x Deluxe Edition)'
    }

    It 'disc-count brackets normalized' {
        Normalize-EditionSuffix 'Garage Inc. (2 CD)' | Should -Be 'Garage Inc. (2 CD)'
    }

    It 'no suffix is no-op' {
        Normalize-EditionSuffix 'Once Sent From The Golden Hall' | Should -Be 'Once Sent From The Golden Hall'
    }

    It 'internal multi-spaces collapsed' {
        Normalize-EditionSuffix 'Album  Name   (Limited  Edition)' | Should -Be 'Album Name (Limited Edition)'
    }
}

Describe 'Test-IsEpSingleFolder' {

    It 'matches " [Single]" suffix' {
        Test-IsEpSingleFolder '2007 - Спящий [Single]' | Should -BeTrue
    }

    It 'matches " (EP)" suffix' {
        Test-IsEpSingleFolder '2014 - Death Walk (EP)' | Should -BeTrue
    }

    It 'matches " [EP]" suffix' {
        Test-IsEpSingleFolder '2012 - Снова и снова [EP]' | Should -BeTrue
    }

    It 'does NOT match album with EP-like word elsewhere' {
        Test-IsEpSingleFolder '1991 - EPiphany Album' | Should -BeFalse
    }

    It 'does NOT match "Live" or "Demo"' {
        Test-IsEpSingleFolder '2008 - Wacken Open Air (Live)' | Should -BeFalse
    }
}

Describe 'Test-IsGroupingFolder' {

    It 'matches "02. Singles & EPs"' {
        Test-IsGroupingFolder '02. Singles & EPs' | Should -BeTrue
        (Test-IsGroupingFolder '02. Singles & EPs' -Kind 'eps').IsEpGrouping | Should -BeTrue
    }

    It 'matches "02. EP"' {
        Test-IsGroupingFolder '02. EP' | Should -BeTrue
    }

    It 'matches "01. Studio Albums"' {
        Test-IsGroupingFolder '01. Studio Albums' | Should -BeTrue
    }

    It 'does NOT match a regular album name' {
        Test-IsGroupingFolder '1998 - Once Sent From The Golden Hall' | Should -BeFalse
    }

    It 'unnumbered "Albums" matches (Dark the Suns)' {
        Test-IsGroupingFolder 'Albums' | Should -BeTrue
    }
}
