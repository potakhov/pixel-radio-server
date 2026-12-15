# Normalize-AlbumArt.ps1: gives every album leaf exactly one cover.jpg at its root.
# - Promotes Cover.jpg / folder.jpg / <album-name>.jpg / single root image to cover.jpg
# - Converts PNG/WebP root images to JPG
# - For albums missing a root image, sources one from Covers/Обложки/Cover/Сovers/Scans
# - Quarantines all artwork/info subfolders to .quarantine/replaced-artwork/
# - Quarantines extra album-root images that aren't cover.jpg
[CmdletBinding()] param([switch]$DryRun)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')

# Subfolder names to remove (case-insensitive). Sourced from lib/Common.ps1 so
# that this list and the one used for album-leaf/disc detection cannot drift -
# see the comment on $script:PreservedSubfolders there.
$artworkSubfolders = $script:PreservedSubfolders
$imageExts = @('.jpg','.jpeg','.png','.webp')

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

function Convert-ImageToJpg {
    param([string]$Source, [string]$Destination)
    & ffmpeg -hide_banner -nostdin -loglevel error -y -i "$Source" -qscale:v 2 "$Destination" 2>$null
    return ($LASTEXITCODE -eq 0 -and (Test-Path -LiteralPath $Destination) -and (Get-Item -LiteralPath $Destination).Length -gt 1024)
}

function Find-BestImageInDir {
    param([string]$Path)
    $imgs = Get-ChildItem -LiteralPath $Path -File -ErrorAction SilentlyContinue |
        Where-Object { $imageExts -contains $_.Extension.ToLowerInvariant() }
    if (-not $imgs) { return $null }
    # Prefer Front.* / Cover.* / Folder.*, else largest
    $preferred = @('front','cover','folder','frontcover','front_cover','box','case','sleeve')
    foreach ($name in $preferred) {
        $hit = $imgs | Where-Object { [IO.Path]::GetFileNameWithoutExtension($_.Name).ToLowerInvariant() -eq $name } | Select-Object -First 1
        if ($hit) { return $hit }
    }
    return ($imgs | Sort-Object Length -Descending | Select-Object -First 1)
}

$stats = @{ renamed=0; converted=0; sourced=0; missing=0; subfoldersRemoved=0; extrasMoved=0 }
$missingList = New-Object System.Collections.Generic.List[string]
$report = New-Object System.Collections.Generic.List[object]

foreach ($a in Get-ArtistFolders) {
    foreach ($leaf in Get-AlbumLeaves -ArtistDir $a) {
        $albumPath = $leaf.LeafPath
        $row = [pscustomobject]@{
            Album            = (Get-RelativePath $albumPath)
            CoverAction      = ''
            ExtraImagesMoved = 0
            SubfoldersRemoved= 0
        }
        $targetCover = Join-Path $albumPath 'cover.jpg'

        # --- Identify candidate cover sources at album root ---
        $rootImages = Get-ChildItem -LiteralPath $albumPath -File -ErrorAction SilentlyContinue |
            Where-Object { $imageExts -contains $_.Extension.ToLowerInvariant() }

        $existingCover = $rootImages | Where-Object { $_.Name -ceq 'cover.jpg' } | Select-Object -First 1
        $caseDiffCover = $rootImages | Where-Object { $_.Name -ieq 'cover.jpg' -and $_.Name -cne 'cover.jpg' } | Select-Object -First 1
        $folderJpg     = $rootImages | Where-Object { $_.Name -ieq 'folder.jpg' } | Select-Object -First 1
        $albumNameJpg  = $rootImages | Where-Object {
            [IO.Path]::GetFileNameWithoutExtension($_.Name) -ieq $leaf.LeafName
        } | Select-Object -First 1

        # --- Step 1: Establish cover.jpg at root ---
        if ($existingCover) {
            $row.CoverAction = 'kept'
        } elseif ($caseDiffCover) {
            if (-not $DryRun) {
                # case-only rename via temp
                $tmp = Join-Path $albumPath ('cover.__tmpcase.jpg')
                Rename-Item -LiteralPath $caseDiffCover.FullName -NewName 'cover.__tmpcase.jpg' -Force
                Rename-Item -LiteralPath $tmp -NewName 'cover.jpg' -Force
            }
            $row.CoverAction = "case-renamed $($caseDiffCover.Name) -> cover.jpg"
            $stats.renamed++
        } elseif ($folderJpg) {
            if (-not $DryRun) { Rename-Item -LiteralPath $folderJpg.FullName -NewName 'cover.jpg' -Force }
            $row.CoverAction = 'renamed folder.jpg -> cover.jpg'
            $stats.renamed++
        } elseif ($albumNameJpg) {
            if (-not $DryRun) { Rename-Item -LiteralPath $albumNameJpg.FullName -NewName 'cover.jpg' -Force }
            $row.CoverAction = "renamed $($albumNameJpg.Name) -> cover.jpg"
            $stats.renamed++
        } else {
            # Try: a single root .jpg or any root image, convert if not jpg
            $singleImg = $rootImages | Where-Object { $_.Extension.ToLowerInvariant() -in @('.jpg','.jpeg','.png','.webp') } | Select-Object -First 1
            if ($singleImg -and $rootImages.Count -eq 1) {
                if ($singleImg.Extension -ieq '.jpg' -or $singleImg.Extension -ieq '.jpeg') {
                    if (-not $DryRun) { Rename-Item -LiteralPath $singleImg.FullName -NewName 'cover.jpg' -Force }
                    $row.CoverAction = "renamed $($singleImg.Name) -> cover.jpg"
                    $stats.renamed++
                } else {
                    if (-not $DryRun -and (Convert-ImageToJpg -Source $singleImg.FullName -Destination $targetCover)) {
                        Move-ArtworkToQuarantine -SourcePath $singleImg.FullName | Out-Null
                    }
                    $row.CoverAction = "converted $($singleImg.Extension.TrimStart('.')) -> cover.jpg"
                    $stats.converted++
                }
            } else {
                # Source from artwork subfolders
                $sourced = $false
                foreach ($sub in $artworkSubfolders) {
                    $subPath = Join-Path $albumPath $sub
                    if (Test-Path -LiteralPath $subPath) {
                        $best = Find-BestImageInDir -Path $subPath
                        if ($best) {
                            if (-not $DryRun) {
                                if ($best.Extension -ieq '.jpg' -or $best.Extension -ieq '.jpeg') {
                                    Copy-Item -LiteralPath $best.FullName -Destination $targetCover -Force
                                } else {
                                    Convert-ImageToJpg -Source $best.FullName -Destination $targetCover | Out-Null
                                }
                            }
                            $row.CoverAction = "sourced from $sub/$($best.Name)"
                            $stats.sourced++
                            $sourced = $true
                            break
                        }
                    }
                }
                if (-not $sourced) {
                    $row.CoverAction = 'NO COVER FOUND'
                    $stats.missing++
                    $missingList.Add($row.Album)
                }
            }
        }

        # --- Step 2: Quarantine remaining root images (back.jpg, cover b.jpg, etc.) ---
        $now = Get-ChildItem -LiteralPath $albumPath -File -ErrorAction SilentlyContinue |
            Where-Object { $imageExts -contains $_.Extension.ToLowerInvariant() -and $_.Name -cne 'cover.jpg' }
        foreach ($extra in $now) {
            if (-not $DryRun) { Move-ArtworkToQuarantine -SourcePath $extra.FullName | Out-Null }
            $row.ExtraImagesMoved++
            $stats.extrasMoved++
        }

        # --- Step 3: Quarantine artwork/info subfolders ---
        foreach ($sub in Get-ChildItem -LiteralPath $albumPath -Directory -ErrorAction SilentlyContinue) {
            if ($artworkSubfolders -contains $sub.Name) {
                # Skip if this subfolder contains any audio (defensive)
                $hasAudio = Get-ChildItem -LiteralPath $sub.FullName -Recurse -File -ErrorAction SilentlyContinue |
                    Where-Object { $script:AudioExtensions -contains $_.Extension.ToLowerInvariant() } |
                    Select-Object -First 1
                if ($hasAudio) { continue }
                if (-not $DryRun) { Move-ArtworkToQuarantine -SourcePath $sub.FullName | Out-Null }
                $row.SubfoldersRemoved++
                $stats.subfoldersRemoved++
            }
        }

        $report.Add($row)
    }
}

# Write report
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Album artwork")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Covers renamed:        $($stats.renamed)")
[void]$sb.AppendLine("- Covers converted:      $($stats.converted)")
[void]$sb.AppendLine("- Covers sourced from subfolder: $($stats.sourced)")
[void]$sb.AppendLine("- Albums still missing a cover: $($stats.missing)")
[void]$sb.AppendLine("- Extra root images moved: $($stats.extrasMoved)")
[void]$sb.AppendLine("- Artwork subfolders quarantined: $($stats.subfoldersRemoved)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Albums still missing a cover")
[void]$sb.AppendLine("")
foreach ($p in $missingList) { [void]$sb.AppendLine("- $p") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## All album actions")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Album | Cover action | Extras moved | Subfolders quarantined |")
[void]$sb.AppendLine("|---|---|---:|---:|")
foreach ($r in $report) {
    [void]$sb.AppendLine("| $($r.Album) | $($r.CoverAction) | $($r.ExtraImagesMoved) | $($r.SubfoldersRemoved) |")
}
Write-UTF8 -Path (Join-Path $script:ReportsPath 'album-artwork.md') -Content $sb.ToString()

Write-Host "Done. renamed=$($stats.renamed) converted=$($stats.converted) sourced=$($stats.sourced) missing=$($stats.missing) extras=$($stats.extrasMoved) subdirs=$($stats.subfoldersRemoved)"
