# lib/Deezer.ps1: artist photos from Deezer's public API (no key), Get-ArtistArtwork's fallback
# when TheAudioDB has none.
# Deezer finds artists by name only, and a name can belong to several bands ("Sundown"), so a photo
# is taken only when the Deezer artist has an album whose title matches one of ours.
# Needs lib/Trim.ps1 (ConvertTo-FoldedText, Get-EditionBase, Get-TitleSimilarity).

function Get-LocalAlbumTitle {
    # '2022 Эйдолон (Deluxe Edition)' -> 'эидолон': the folder name without its year or edition, folded.
    param([Parameter(Mandatory)][string]$FolderName)
    return Get-EditionBase ($FolderName -replace '^\d{4}\s*[-–]?\s*', '')
}

function Test-DeezerAlbumMatch {
    # True when a Deezer album title is one of the local albums: equal once folded and stripped of
    # editions, or near enough (0.9, for 'Shadows Of The Dying Sun' vs 'Shadows of the Dying Sun Live').
    param([string[]]$Local, [string[]]$Remote)
    $ours = @($Local | Where-Object { $_ } | ForEach-Object { Get-LocalAlbumTitle $_ } | Where-Object { $_ })
    foreach ($r in $Remote) {
        if (-not $r) { continue }
        $t = Get-EditionBase $r
        if (-not $t) { continue }
        foreach ($o in $ours) {
            if ($o -eq $t -or (Get-TitleSimilarity $o $t) -ge 0.9) { return $true }
        }
    }
    return $false
}

function Get-DeezerArtistPhoto {
    # The URL of the artist's photo (1000 px), or $null. -AlbumFolders: the artist's album folder names.
    # Returns @{ Url; Reason } so the report can say why there was none.
    param([Parameter(Mandatory)][string]$Name, [string[]]$AlbumFolders, [int]$RequestDelayMs = 300)
    $want = ConvertTo-FoldedText $Name
    try {
        $r = Invoke-RestMethod -Uri ("https://api.deezer.com/search/artist?limit=10&q=" + [uri]::EscapeDataString($Name)) -TimeoutSec 15 -ErrorAction Stop
    } catch {
        return @{ Url = $null; Reason = 'deezer search failed' }
    }
    $cands = @($r.data | Where-Object { (ConvertTo-FoldedText $_.name) -eq $want })
    if (-not $cands) { return @{ Url = $null; Reason = 'no deezer artist by that name' } }
    foreach ($c in $cands) {
        Start-Sleep -Milliseconds $RequestDelayMs
        try {
            $al = Invoke-RestMethod -Uri "https://api.deezer.com/artist/$($c.id)/albums?limit=100" -TimeoutSec 15 -ErrorAction Stop
        } catch { continue }
        if (-not (Test-DeezerAlbumMatch -Local $AlbumFolders -Remote @($al.data | ForEach-Object { $_.title }))) { continue }
        $url = $c.picture_xl
        # an artist without a photo has the placeholder: .../images/artist//1000x1000-...
        if (-not $url -or $url -match '/images/artist//') { return @{ Url = $null; Reason = 'deezer artist has no photo' } }
        return @{ Url = $url; Reason = "deezer artist $($c.id)" }
    }
    return @{ Url = $null; Reason = 'no deezer artist with a matching album' }
}
