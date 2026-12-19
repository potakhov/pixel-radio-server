# Get-ArtistArtwork.ps1: artist-level artwork. Converts PNG -> JPG and fetches a missing
# folder/backdrop/logo from TheAudioDB. PNG originals go to .quarantine/replaced-artwork/.
# A missing photo (folder.jpg) falls back to Deezer, taken only when the Deezer artist has one
# of our albums (lib/Deezer.ps1); Deezer has no backdrops or logos.
# Names TheAudioDB knows under another spelling go in <catalog>/artist-aliases.json:
#   { "Folder Name": ["Other Spelling", "Транслитерация"] }
# -Artist limits the pass to those artist folders (Process-Intake passes its new artists).
[CmdletBinding()] param([switch]$DryRun, [int]$RequestDelayMs = 300, [string[]]$Artist)

. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Trim.ps1')
. (Join-Path $PSScriptRoot 'lib\Deezer.ps1')

# Ensure replaced-artwork bucket exists in the valid-bucket list
# (Move-ToQuarantine validates the bucket name). Patch the function locally.
function Move-ArtworkToQuarantine {
    param([Parameter(Mandatory)][string]$SourcePath)
    $rel = Get-RelativePath -Path $SourcePath
    $dest = Join-Path (Join-Path $script:QuarantinePath 'replaced-artwork') $rel
    $destParent = [System.IO.Path]::GetDirectoryName($dest)
    if ($destParent -and -not (Test-Path -LiteralPath $destParent)) {
        New-Item -ItemType Directory -Path $destParent -Force | Out-Null
    }
    if (Test-Path -LiteralPath $dest) {
        $i = 1
        do { $cand = "$dest.dup$i"; $i++ } while (Test-Path -LiteralPath $cand)
        $dest = $cand
    }
    Move-Item -LiteralPath $SourcePath -Destination $dest -Force
    return $dest
}

$slots = @('folder','backdrop','logo')
$slotToTadbField = @{
    folder   = 'strArtistThumb'
    backdrop = 'strArtistFanart'
    logo     = 'strArtistLogo'
}

function Convert-ImageToJpg {
    param([string]$Source, [string]$Destination)
    # White background for transparent images, q:v 2 high quality
    & ffmpeg -hide_banner -nostdin -loglevel error -y `
        -i "$Source" -vf "scale='iw':'ih',format=rgba,colorkey=0x00000000:0.0:0.0,format=rgba,split[a][b];[a]alphaextract[mask];[b]format=rgb24[rgb];[rgb][mask]alphamerge,format=rgb24,pad=iw:ih:0:0:white" `
        -qscale:v 2 "$Destination" 2>$null
    if ($LASTEXITCODE -ne 0) {
        # Fallback for plain images: just transcode
        & ffmpeg -hide_banner -nostdin -loglevel error -y -i "$Source" -qscale:v 2 "$Destination" 2>$null
    }
    return $LASTEXITCODE -eq 0 -and (Test-Path -LiteralPath $Destination) -and (Get-Item -LiteralPath $Destination).Length -gt 1024
}

function Get-TheAudioDbArtist {
    param([string]$Name)
    # The folder name first, then any aliases
    $tries = @($Name)
    # Other spellings to try (transliterations, typos in folder names), from the
    # optional artist-aliases.json next to tracks.csv. Matched case-insensitively.
    $aliases = @{}
    $aliasFile = Join-Path $script:CatalogPath 'artist-aliases.json'
    if (Test-Path -LiteralPath $aliasFile) {
        try {
            (Get-Content -LiteralPath $aliasFile -Raw -Encoding utf8 | ConvertFrom-Json).PSObject.Properties |
                ForEach-Object { $aliases[$_.Name] = @($_.Value) }
        } catch { Write-Host "  could not read $aliasFile`: $_" -ForegroundColor Yellow }
    }
    $key = $aliases.Keys | Where-Object { $_ -ieq $Name } | Select-Object -First 1
    if ($key) { $tries += $aliases[$key] }
    foreach ($q in $tries) {
        $url = "https://www.theaudiodb.com/api/v1/json/123/search.php?s=" + [uri]::EscapeDataString($q)
        try {
            $r = Invoke-RestMethod -Uri $url -TimeoutSec 15 -ErrorAction Stop
            if ($r -and $r.artists -and $r.artists.Count -ge 1) {
                return $r.artists[0]
            }
        } catch { }
        Start-Sleep -Milliseconds $RequestDelayMs
    }
    return $null
}

function Save-UrlToFile {
    param([string]$Url, [string]$Destination)
    try {
        Invoke-WebRequest -Uri $Url -OutFile $Destination -TimeoutSec 60 -ErrorAction Stop
        return (Test-Path -LiteralPath $Destination) -and (Get-Item -LiteralPath $Destination).Length -gt 1024
    } catch {
        return $false
    }
}

$report = New-Object System.Collections.Generic.List[object]

foreach ($a in (Get-ArtistFolders | Where-Object { -not $Artist -or $Artist -contains $_.Name })) {
    $artistRow = [pscustomobject]@{
        artist  = $a.Name
        folder  = 'none'
        backdrop= 'none'
        logo    = 'none'
        notes   = ''
    }

    # --- 1. Inventory existing files for each slot ---
    $existing = @{}
    foreach ($s in $slots) { $existing[$s] = @() }
    foreach ($f in Get-ChildItem -LiteralPath $a.FullName -File -ErrorAction SilentlyContinue) {
        $base = [IO.Path]::GetFileNameWithoutExtension($f.Name).ToLowerInvariant()
        if ($slots -contains $base -and $f.Extension.ToLowerInvariant() -in @('.jpg','.jpeg','.png','.webp')) {
            $existing[$base] += $f
        }
    }

    # --- 2. For each slot: ensure exactly one image file ---
    # logo slot keeps PNG transparency (logos are shown over dark backgrounds);
    # folder/backdrop are normalized to JPG.
    foreach ($s in $slots) {
        $files = $existing[$s]
        $jpgFile = $files | Where-Object { $_.Extension.ToLowerInvariant() -in @('.jpg','.jpeg') } | Select-Object -First 1
        $pngFile = $files | Where-Object { $_.Extension.ToLowerInvariant() -eq '.png' } | Select-Object -First 1
        $webpFile = $files | Where-Object { $_.Extension.ToLowerInvariant() -eq '.webp' } | Select-Object -First 1
        $targetJpg = Join-Path $a.FullName "$s.jpg"
        $targetPng = Join-Path $a.FullName "$s.png"
        $isLogo    = ($s -eq 'logo')

        if ($isLogo) {
            if ($pngFile) {
                # Have PNG. Quarantine any JPG/webp duplicates.
                foreach ($extra in @($jpgFile, $webpFile)) {
                    if ($extra) {
                        if (-not $DryRun) { Move-ArtworkToQuarantine -SourcePath $extra.FullName | Out-Null }
                        $artistRow.$s = if ($artistRow.$s -eq 'none') { 'kept png; quarantined ' + $extra.Extension } else { $artistRow.$s + '; quarantined ' + $extra.Extension }
                    }
                }
                if ($artistRow.$s -eq 'none') { $artistRow.$s = 'kept png' }
                continue
            }
            # No local PNG - fall through to TADB fetch (logo target is PNG only)
        } else {
            if ($jpgFile -and ($jpgFile.Extension -eq '.jpeg')) {
                if (-not $DryRun) { Rename-Item -LiteralPath $jpgFile.FullName -NewName "$s.jpg" -Force }
                $artistRow.$s = 'renamed jpeg->jpg'
                $jpgFile = Get-Item -LiteralPath $targetJpg -ErrorAction SilentlyContinue
            }

            if ($jpgFile) {
                foreach ($extra in @($pngFile, $webpFile)) {
                    if ($extra) {
                        if (-not $DryRun) { Move-ArtworkToQuarantine -SourcePath $extra.FullName | Out-Null }
                        $artistRow.$s = if ($artistRow.$s -eq 'none') { 'kept jpg; quarantined ' + $extra.Extension } else { $artistRow.$s + '; quarantined ' + $extra.Extension }
                    }
                }
                if ($artistRow.$s -eq 'none') { $artistRow.$s = 'kept' }
                continue
            }

            if ($pngFile -or $webpFile) {
                $src = if ($pngFile) { $pngFile } else { $webpFile }
                if (-not $DryRun) {
                    $ok = Convert-ImageToJpg -Source $src.FullName -Destination $targetJpg
                    if ($ok) {
                        Move-ArtworkToQuarantine -SourcePath $src.FullName | Out-Null
                        $artistRow.$s = "converted $($src.Extension.TrimStart('.'))->jpg"
                    } else {
                        $artistRow.$s = "conversion failed ($($src.Extension.TrimStart('.')))"
                    }
                } else {
                    $artistRow.$s = "[dryrun] would convert $($src.Extension.TrimStart('.'))->jpg"
                }
                continue
            }
        }

        # Nothing available locally — try TheAudioDB
        # Lazy-load: only call API if at least one slot is missing for this artist.
        # We share the result across slots via a per-artist cache.
        if (-not $artistRow.PSObject.Properties['_tadb']) {
            $artistRow | Add-Member -NotePropertyName _tadb -NotePropertyValue (Get-TheAudioDbArtist -Name $a.Name)
        }
        $tadb = $artistRow._tadb
        $field = $slotToTadbField[$s]
        $url = if ($tadb) { $tadb.$field } else { $null }
        $why = if ($tadb) { "no $field on API" } else { 'no API match' }
        if (-not $url -and $s -eq 'folder') {
            $albums = @(Get-ChildItem -LiteralPath $a.FullName -Directory -ErrorAction SilentlyContinue | ForEach-Object { $_.Name })
            $dz = Get-DeezerArtistPhoto -Name $a.Name -AlbumFolders $albums -RequestDelayMs $RequestDelayMs
            $url = $dz.Url
            $why += "; $($dz.Reason)"
            if ($url) { $artistRow.notes = "photo from Deezer ($($dz.Reason))" }
        }
        if (-not $url) {
            $artistRow.$s = "missing ($why)"
            continue
        }
        # Download to a temp file with the correct extension.
        # logo: keep PNG transparency. folder/backdrop: normalize to JPG.
        $ext = [IO.Path]::GetExtension($url).ToLowerInvariant()
        if (-not $ext) { $ext = '.jpg' }
        $tmp = Join-Path $a.FullName "$s.dl$ext"
        if ($DryRun) {
            $artistRow.$s = "[dryrun] would fetch $url"
            continue
        }
        $downloaded = Save-UrlToFile -Url $url -Destination $tmp
        if (-not $downloaded) {
            $artistRow.$s = 'API match but download failed'
            continue
        }
        if ($isLogo) {
            if ($ext -eq '.png') {
                Move-Item -LiteralPath $tmp -Destination $targetPng -Force
                $artistRow.$s = 'fetched PNG'
            } else {
                # TADB returned a non-PNG logo - rare; keep original ext alongside marker
                $artistRow.$s = "TADB logo is $ext (skipped to preserve transparency)"
                Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
            }
        } else {
            if ($ext -in @('.jpg','.jpeg')) {
                Move-Item -LiteralPath $tmp -Destination $targetJpg -Force
                $artistRow.$s = 'fetched (JPG)'
            } else {
                $ok = Convert-ImageToJpg -Source $tmp -Destination $targetJpg
                Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
                if ($ok) {
                    $artistRow.$s = "fetched ($($ext.TrimStart('.'))) + converted"
                } else {
                    $artistRow.$s = 'fetched but conversion failed'
                }
            }
        }
        Start-Sleep -Milliseconds $RequestDelayMs
    }
    if ($artistRow.PSObject.Properties['_tadb']) { $artistRow.PSObject.Properties.Remove('_tadb') }
    $report.Add($artistRow)
    Write-Host ("[{0,-25}] folder={1} backdrop={2} logo={3}" -f $a.Name, $artistRow.folder, $artistRow.backdrop, $artistRow.logo)
}

# Write report
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Artist artwork")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Artist | folder.jpg | backdrop.jpg | logo.png | Notes |")
[void]$sb.AppendLine("|---|---|---|---|---|")
foreach ($r in $report) {
    [void]$sb.AppendLine("| $($r.artist) | $($r.folder) | $($r.backdrop) | $($r.logo) | $($r.notes) |")
}
Write-UTF8 -Path (Join-Path $script:ReportsPath 'artist-artwork.md') -Content $sb.ToString()
Write-Host "Wrote artist-artwork.md"
