# Pester 5.x tests, offline (the requests are mocked). Run with: Invoke-Pester ./lib/Popularity.Tests.ps1 (from intake/scripts)
BeforeAll {
    . (Join-Path $PSScriptRoot 'Trim.ps1')
    . (Join-Path $PSScriptRoot 'Deezer.ps1')
    . (Join-Path $PSScriptRoot 'Popularity.ps1')
}

Describe 'Format-LuceneTerm' {
    It 'quotes the phrase and escapes quotes and backslashes' {
        Format-LuceneTerm 'Say "Hi" \ now' | Should -Be '"Say \"Hi\" \\ now"'
    }
}

Describe 'Get-ArtistMbid' {
    BeforeEach {
        Mock Invoke-PopularityRequest -ParameterFilter { $Uri -like '*/artist/?query=*' } {
            [pscustomobject]@{ artists = @(
                [pscustomobject]@{ id = 'namesake'; name = 'Sundown'; score = 100 },
                [pscustomobject]@{ id = 'ours'; name = 'Sundown'; score = 100 },
                [pscustomobject]@{ id = 'other'; name = 'Sundown Sky'; score = 90 }) }
        }
        Mock Invoke-PopularityRequest -ParameterFilter { $Uri -like '*release-group?artist=namesake*' } {
            [pscustomobject]@{ 'release-groups' = @([pscustomobject]@{ title = 'Glimpses' }) }
        }
        Mock Invoke-PopularityRequest -ParameterFilter { $Uri -like '*release-group?artist=ours*' } {
            [pscustomobject]@{ 'release-groups' = @([pscustomobject]@{ title = 'Design 19' }) }
        }
    }
    It 'takes the namesake that has one of our albums' {
        Get-ArtistMbid -Name 'Sundown' -AlbumFolders @('1997 Design 19 (Remastered)') | Should -Be 'ours'
    }
    It 'takes none when no namesake has one' {
        Get-ArtistMbid -Name 'Sundown' -AlbumFolders @('2001 Nothing Like It') | Should -BeNullOrEmpty
    }
}

Describe 'Get-SongListeners' {
    BeforeEach {
        Mock Invoke-PopularityRequest -ParameterFilter { $Uri -like '*/recording/?query=*' } {
            [pscustomobject]@{ recordings = @(
                [pscustomobject]@{ id = 'a'; title = 'Remnant' },
                [pscustomobject]@{ id = 'b'; title = 'Remnant (2021 Remaster)' },
                [pscustomobject]@{ id = 'c'; title = 'Remnant (Instrumental)' }) }
        }
        Mock Invoke-PopularityRequest -ParameterFilter { $Uri -like '*/popularity/recording' } {
            $script:asked = @($Body.recording_mbids)
            @([pscustomobject]@{ recording_mbid = 'a'; total_user_count = 375 },
              [pscustomobject]@{ recording_mbid = 'b'; total_user_count = $null })
        }
    }
    It 'counts every recording of the same song, not other versions, and takes the best' {
        Get-SongListeners -ArtistMbid 'x' -Title 'Remnant' | Should -Be 375
        $script:asked | Should -Be @('a', 'b')
    }
    It 'is 0 when the artist has no such song' {
        Get-SongListeners -ArtistMbid 'x' -Title 'Nothing Here' | Should -Be 0
    }
}

Describe 'Get-ArtistPopularity' {
    It 'cannot rank when a lookup fails, and says why' {
        Mock Invoke-PopularityRequest { throw 'busy' }
        $p = Get-ArtistPopularity -Name 'Anyone' -AlbumFolders @()
        $p.Users | Should -Be 0
        $p.Why | Should -BeLike 'lookup failed*'
    }
}
