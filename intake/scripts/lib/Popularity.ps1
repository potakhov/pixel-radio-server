# lib/Popularity.ps1: how popular a song is next to its artist, for the trim (Trim-Intake.ps1):
# ListenBrainz listener counts (no key).
#   - MusicBrainz finds the artist by name. As the Deezer photo fallback and Pixel Radio's artist graph do, a candidate
#     is taken only when it has one of our albums, so a namesake band never ranks our songs.
#   - Its songs are found by title among that artist's recordings. Every recording of the same song
#     (Get-SongKey: a remaster is the same, a live or instrumental version is not) counts, the best one wins.
#   - ListenBrainz says how many of its users listened to the artist and to each recording.
# Needs lib/Trim.ps1 (ConvertTo-FoldedText, Get-SongKey) and lib/Deezer.ps1 (Test-DeezerAlbumMatch).
# Lookups throw when a service fails, so the caller can keep a release it couldn't rank.

# MusicBrainz asks every client to say who it is: MUSICBRAINZ_CONTACT (an email or URL), as for the analyzer.
$script:PopUserAgent = "pixel-radio-intake/1.0 ( $(if ($env:MUSICBRAINZ_CONTACT) { $env:MUSICBRAINZ_CONTACT } else { 'https://github.com/potakhov/pixel-radio-server' }) )"
$script:MbLastCall = [datetime]::MinValue

function Invoke-PopularityRequest {
    # One request, paced to MusicBrainz's one a second; retried on 429/50x and timeouts, up to 5 tries.
    param([Parameter(Mandatory)][string]$Uri, [object]$Body)
    for ($attempt = 1; ; $attempt++) {
        if ($Uri -like 'https://musicbrainz.org/*') {
            $wait = 1100 - ((Get-Date) - $script:MbLastCall).TotalMilliseconds
            if ($wait -gt 0) { Start-Sleep -Milliseconds ([int]$wait) }
            $script:MbLastCall = Get-Date
        }
        $req = @{ Uri = $Uri; UserAgent = $script:PopUserAgent; Headers = @{ Accept = 'application/json' }; TimeoutSec = 30; ErrorAction = 'Stop' }
        if ($null -ne $Body) { $req.Method = 'Post'; $req.ContentType = 'application/json'; $req.Body = ($Body | ConvertTo-Json -Compress -Depth 4) }
        try { return Invoke-RestMethod @req }
        catch {
            $code = [int]($_.Exception.Response.StatusCode)
            $transient = $code -in 429, 502, 503, 504 -or $_.Exception -is [System.Threading.Tasks.TaskCanceledException]
            if (-not $transient -or $attempt -ge 5) { throw }
            Start-Sleep -Seconds (4 * $attempt)   # MusicBrainz says "busy" in bursts: 4 + 8 + 12 + 16 s
        }
    }
}

function Format-LuceneTerm {
    # A phrase for a MusicBrainz search: quotes and backslashes escaped.
    param([AllowEmptyString()][string]$Text)
    return '"' + ($Text -replace '([\\"])', '\$1') + '"'
}

function Get-ArtistMbid {
    # The MusicBrainz artist named $Name that has one of $AlbumFolders, or $null.
    param([Parameter(Mandatory)][string]$Name, [string[]]$AlbumFolders)
    $want = ConvertTo-FoldedText $Name
    $q = [uri]::EscapeDataString('artist:' + (Format-LuceneTerm $Name))
    $res = Invoke-PopularityRequest "https://musicbrainz.org/ws/2/artist/?query=$q&limit=8&fmt=json"
    $cands = @($res.artists | Where-Object {
        $_.score -ge 80 -and ((ConvertTo-FoldedText $_.name) -eq $want -or
            @($_.aliases | Where-Object { (ConvertTo-FoldedText $_.name) -eq $want }).Count)
    } | Select-Object -First 4)
    foreach ($c in $cands) {
        $rg = Invoke-PopularityRequest "https://musicbrainz.org/ws/2/release-group?artist=$($c.id)&limit=100&fmt=json"
        if (Test-DeezerAlbumMatch -Local $AlbumFolders -Remote @($rg.'release-groups' | ForEach-Object { $_.title })) { return $c.id }
    }
    return $null
}

function Get-ArtistPopularity {
    # @{ Mbid; Users; Why }: the artist's ListenBrainz listeners. Users is 0 when it can't be ranked, and Why says why.
    param([Parameter(Mandatory)][string]$Name, [string[]]$AlbumFolders)
    try {
        $mbid = Get-ArtistMbid -Name $Name -AlbumFolders $AlbumFolders
        if (-not $mbid) { return @{ Mbid = $null; Users = 0; Why = 'artist not confirmed on MusicBrainz' } }
        $p = Invoke-PopularityRequest 'https://api.listenbrainz.org/1/popularity/artist' -Body @{ artist_mbids = @($mbid) }
        $users = [double](@($p)[0].total_user_count)
        if ($users -le 0) { return @{ Mbid = $mbid; Users = 0; Why = 'no listeners on ListenBrainz' } }
        return @{ Mbid = $mbid; Users = $users; Why = $null }
    } catch {
        return @{ Mbid = $null; Users = 0; Why = "lookup failed: $($_.Exception.Message)" }
    }
}

function Get-SongListeners {
    # ListenBrainz listeners of the artist's best-heard recording of this song; 0 when there is none. Throws on a failed lookup.
    param([Parameter(Mandatory)][string]$ArtistMbid, [Parameter(Mandatory)][string]$Title)
    $key = (Get-SongKey $Title).Key
    $q = [uri]::EscapeDataString('recording:' + (Format-LuceneTerm $Title) + " AND arid:$ArtistMbid")
    $res = Invoke-PopularityRequest "https://musicbrainz.org/ws/2/recording/?query=$q&limit=50&fmt=json"
    $ids = @($res.recordings | Where-Object { (Get-SongKey $_.title).Key -eq $key } | ForEach-Object { $_.id } | Select-Object -Unique)
    if (-not $ids) { return 0 }
    $p = Invoke-PopularityRequest 'https://api.listenbrainz.org/1/popularity/recording' -Body @{ recording_mbids = $ids }
    return [double](@($p | ForEach-Object { [double]$_.total_user_count } | Measure-Object -Maximum).Maximum)
}
