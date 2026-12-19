# Normalize-Tags.ps1: normalizes the ID3 tags of every MP3 in the walked tree (MUSIC_ROOT,
# which Process-Intake points at its staging run) using TagLibSharp. Sets AlbumArtist (forced), Album/Year/Track #/Track total
# (forced), preserves Artist/Title unless missing, replaces embedded cover
# art with the album leaf's cover.jpg, strips ID3v1, writes ID3v2.3 UTF-16.
#
# Switches:
#   -Artist <name>      restrict to a single artist folder (pilot)
#   -DryRun             read + diff but do not save
#   -VerifyIdempotent   after writes, re-scan and assert zero further changes
[CmdletBinding()]
param(
    [string]$Artist = '',
    [switch]$DryRun,
    [switch]$VerifyIdempotent
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')

Import-TagLib
[TagLib.Id3v2.Tag]::DefaultVersion       = 3
[TagLib.Id3v2.Tag]::ForceDefaultVersion  = $true
[TagLib.Id3v2.Tag]::DefaultEncoding      = [TagLib.StringType]::UTF16

function Get-TrackInfoFromFilename {
    param([Parameter(Mandatory)][string]$BaseName)
    if ($BaseName -match '^\s*(\d{1,3})\s+-\s+(.+)$') {
        return [pscustomobject]@{ Track=[int]$Matches[1]; Title=$Matches[2].Trim() }
    }
    if ($BaseName -match '^\s*(\d{1,3})[\.\-\s_]+(.+)$') {
        return [pscustomobject]@{ Track=[int]$Matches[1]; Title=$Matches[2].Trim() }
    }
    return [pscustomobject]@{ Track=$null; Title=$BaseName }
}

function Compare-FrontCover {
    param($Pictures, [byte[]]$CoverBytes)
    if (-not $CoverBytes) { return $false }
    if ($Pictures.Length -ne 1) { return $false }
    $p = $Pictures[0]
    if ($p.Type -ne [TagLib.PictureType]::FrontCover) { return $false }
    if ($p.MimeType -ne 'image/jpeg' -and $p.MimeType -ne 'image/jpg') { return $false }
    if ($p.Data.Count -ne $CoverBytes.Length) { return $false }
    $existing = $p.Data.Data
    for ($i = 0; $i -lt $existing.Length; $i++) {
        if ($existing[$i] -ne $CoverBytes[$i]) { return $false }
    }
    return $true
}

function New-FrontCoverPicture {
    param([Parameter(Mandatory)][byte[]]$Bytes)
    $pic = [TagLib.Picture]::new()
    $pic.Type = [TagLib.PictureType]::FrontCover
    $pic.Description = 'Cover'
    $pic.MimeType = 'image/jpeg'
    $pic.Data = [TagLib.ByteVector]::new($Bytes)
    return $pic
}

$stats = [pscustomobject]@{
    Albums          = 0
    Files           = 0
    Changed         = 0
    Unchanged       = 0
    Errors          = 0
    NoCover         = 0
    UnparsedYear    = 0
    UnparsedTrack   = 0
    FieldAlbumArtist= 0
    FieldArtist     = 0
    FieldAlbum      = 0
    FieldYear       = 0
    FieldTrack      = 0
    FieldTrackTotal = 0
    FieldDisc       = 0
    FieldDiscTotal  = 0
    FieldTitle      = 0
    FieldPicture    = 0
    FieldId3v1Strip = 0
}
$missingCover  = New-Object System.Collections.Generic.List[string]
$unparsedYear  = New-Object System.Collections.Generic.List[string]
$unparsedTrack = New-Object System.Collections.Generic.List[string]
$errors        = New-Object System.Collections.Generic.List[object]

function Update-OneFile {
    param(
        [Parameter(Mandatory)][string]$FilePath,
        [Parameter(Mandatory)][string]$ArtistName,
        [Parameter(Mandatory)][string]$AlbumName,
        [Parameter(Mandatory)][int]$Year,
        [Parameter(Mandatory)][int]$DiscNum,
        [Parameter(Mandatory)][int]$DiscTotal,
        [Parameter(Mandatory)][int]$TrackTotal,
        [AllowNull()][byte[]]$CoverBytes
    )

    $stats.Files++
    try {
        $tlf = [TagLib.File]::Create($FilePath)
    } catch {
        $stats.Errors++
        $errors.Add([pscustomobject]@{ Path=(Get-RelativePath $FilePath); Reason=$_.Exception.Message })
        return
    }
    try {
        $tag = $tlf.Tag
        # The ID3v2 tag on its own: $tag also reads ID3v1, which is stripped below, so a
        # title or artist only ID3v1 held must be copied into ID3v2 now or it is lost
        # (and the next pass "fills" it from the file name instead).
        $v2 = $tlf.GetTag([TagLib.TagTypes]::Id3v2, $true)
        $baseName = [System.IO.Path]::GetFileNameWithoutExtension($FilePath)
        $tinfo = Get-TrackInfoFromFilename -BaseName $baseName
        if ($null -eq $tinfo.Track) {
            $unparsedTrack.Add((Get-RelativePath $FilePath))
            $stats.UnparsedTrack++
        }
        $trackTarget = if ($tinfo.Track) { [uint32]$tinfo.Track } else { [uint32]$tag.Track }

        # Targets
        $existingArtist = if ($tag.Performers -and $tag.Performers.Length -gt 0) { $tag.Performers[0] } else { '' }
        $existingTitle  = $tag.Title
        $artistTarget   = if ([string]::IsNullOrWhiteSpace($existingArtist)) { $ArtistName } else { $existingArtist }
        $titleTarget    = if ([string]::IsNullOrWhiteSpace($existingTitle))  { $tinfo.Title } else { $existingTitle }

        $changed = $false

        # AlbumArtist (forced)
        $curAA = if ($tag.AlbumArtists -and $tag.AlbumArtists.Length -gt 0) { $tag.AlbumArtists -join '/' } else { '' }
        if ($curAA -cne $ArtistName) {
            $tag.AlbumArtists = @($ArtistName)
            $stats.FieldAlbumArtist++
            $changed = $true
        }

        # Artist (only if missing from ID3v2: kept from ID3v1, else the folder's artist)
        if (-not ($v2.Performers -and $v2.Performers.Length -gt 0)) {
            $tag.Performers = if ([string]::IsNullOrWhiteSpace($existingArtist)) { @($ArtistName) } else { @($tag.Performers) }
            $stats.FieldArtist++
            $changed = $true
        }

        # Album (forced - stripped of edition)
        if ($tag.Album -cne $AlbumName) {
            $tag.Album = $AlbumName
            $stats.FieldAlbum++
            $changed = $true
        }

        # Year (forced when parsed)
        if ($Year -gt 0) {
            if ([uint32]$tag.Year -ne [uint32]$Year) {
                $tag.Year = [uint32]$Year
                $stats.FieldYear++
                $changed = $true
            }
        }

        # Track # (forced when parsed)
        if ($trackTarget -gt 0) {
            if ([uint32]$tag.Track -ne $trackTarget) {
                $tag.Track = $trackTarget
                $stats.FieldTrack++
                $changed = $true
            }
        }

        # Track total
        if ($TrackTotal -gt 0) {
            if ([uint32]$tag.TrackCount -ne [uint32]$TrackTotal) {
                $tag.TrackCount = [uint32]$TrackTotal
                $stats.FieldTrackTotal++
                $changed = $true
            }
        }

        # Disc # / Total
        if ($DiscTotal -gt 0) {
            if ([uint32]$tag.Disc -ne [uint32]$DiscNum) {
                $tag.Disc = [uint32]$DiscNum
                $stats.FieldDisc++
                $changed = $true
            }
            if ([uint32]$tag.DiscCount -ne [uint32]$DiscTotal) {
                $tag.DiscCount = [uint32]$DiscTotal
                $stats.FieldDiscTotal++
                $changed = $true
            }
        }

        # Title (only if missing from ID3v2: kept from ID3v1, else from the file name)
        if ([string]::IsNullOrWhiteSpace($v2.Title)) {
            $tag.Title = $titleTarget
            $stats.FieldTitle++
            $changed = $true
        }

        # Embedded cover
        if ($CoverBytes) {
            $matchesCover = Compare-FrontCover -Pictures $tag.Pictures -CoverBytes $CoverBytes
            if (-not $matchesCover) {
                $tag.Pictures = @(New-FrontCoverPicture -Bytes $CoverBytes)
                $stats.FieldPicture++
                $changed = $true
            }
        }

        # Strip ID3v1. TagTypes synthesizes an in-memory v1 tag even when none
        # exists in the file, and Save() persists it - so the removal must be
        # unconditional or every write silently re-adds the tag we just stripped.
        # Only a v1 tag genuinely on disk counts as a change worth rewriting for.
        if (($tlf.TagTypesOnDisk -band [TagLib.TagTypes]::Id3v1) -ne 0) {
            $stats.FieldId3v1Strip++
            $changed = $true
        }
        $tlf.RemoveTags([TagLib.TagTypes]::Id3v1)

        if ($changed) {
            if (-not $DryRun) { $tlf.Save() }
            $stats.Changed++
        } else {
            $stats.Unchanged++
        }
    } catch {
        $stats.Errors++
        $errors.Add([pscustomobject]@{ Path=(Get-RelativePath $FilePath); Reason=$_.Exception.Message })
    } finally {
        $tlf.Dispose()
    }
}

$artistDirs = if ($Artist) {
    $p = Join-Path $script:RootPath $Artist
    if (-not (Test-Path -LiteralPath $p)) { throw "Artist folder not found: $p" }
    @(Get-Item -LiteralPath $p)
} else {
    Get-ArtistFolders
}

Write-Host "Tags: normalizing over $($artistDirs.Count) artist folder(s)$(if($DryRun){' [DRY RUN]'})"

foreach ($artistDir in $artistDirs) {
    $artistName = $artistDir.Name
    $leaves = Get-AlbumLeaves -ArtistDir $artistDir
    foreach ($leaf in $leaves) {
        $stats.Albums++
        $parsed = Parse-AlbumFolder -FolderName $leaf.LeafName -ArtistName $artistName
        $yearForTag = 0
        if ($parsed.Matched -and $parsed.Year) {
            $yearForTag = [int]$parsed.Year
        } else {
            $unparsedYear.Add((Get-RelativePath $leaf.LeafPath))
            $stats.UnparsedYear++
        }
        $albumNameForTag = if ($parsed.Matched) { Normalize-EditionSuffix $parsed.Name } else { $leaf.LeafName }
        if ([string]::IsNullOrWhiteSpace($albumNameForTag)) { $albumNameForTag = $leaf.LeafName }

        $coverPath  = Join-Path $leaf.LeafPath 'cover.jpg'
        $coverBytes = $null
        if (Test-Path -LiteralPath $coverPath) {
            try { $coverBytes = [System.IO.File]::ReadAllBytes($coverPath) } catch { $coverBytes = $null }
        } else {
            $missingCover.Add((Get-RelativePath $leaf.LeafPath))
            $stats.NoCover++
        }

        $subs = Get-ChildItem -LiteralPath $leaf.LeafPath -Directory -ErrorAction SilentlyContinue |
            Where-Object { $script:PreservedSubfolders -notcontains $_.Name }
        $cdDirs = @($subs | Where-Object { $_.Name -match '^(?i)(CD|Disc|Диск)\s*(\d+|[IVX]+|One|Two|Three|Four|Five|Six)\b' })

        if ($cdDirs.Count -gt 0) {
            $totalDiscs = $cdDirs.Count
            $idx = 0
            foreach ($cd in ($cdDirs | Sort-Object Name)) {
                $idx++
                $discNum = $idx
                if ($cd.Name -match '^(?i)(?:CD|Disc|Диск)\s*(\d+)') { $discNum = [int]$Matches[1] }
                $audio = Get-ChildItem -LiteralPath $cd.FullName -File -ErrorAction SilentlyContinue |
                    Where-Object { $_.Extension -ieq '.mp3' }
                $trackTotal = @($audio).Count
                foreach ($file in $audio) {
                    Update-OneFile -FilePath $file.FullName -ArtistName $artistName -AlbumName $albumNameForTag `
                        -Year $yearForTag -DiscNum $discNum -DiscTotal $totalDiscs -TrackTotal $trackTotal `
                        -CoverBytes $coverBytes
                }
            }
        } else {
            $audio = Get-ChildItem -LiteralPath $leaf.LeafPath -File -ErrorAction SilentlyContinue |
                Where-Object { $_.Extension -ieq '.mp3' }
            $trackTotal = @($audio).Count
            foreach ($file in $audio) {
                Update-OneFile -FilePath $file.FullName -ArtistName $artistName -AlbumName $albumNameForTag `
                    -Year $yearForTag -DiscNum 0 -DiscTotal 0 -TrackTotal $trackTotal `
                    -CoverBytes $coverBytes
            }
        }
    }
}

# Report
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Tags")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
if ($DryRun) { [void]$sb.AppendLine("Mode: DRY RUN (no writes)") }
if ($Artist) { [void]$sb.AppendLine("Scope: artist = $Artist") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Summary")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Albums seen:       $($stats.Albums)")
[void]$sb.AppendLine("- Files seen:        $($stats.Files)")
[void]$sb.AppendLine("- Files changed:     $($stats.Changed)")
[void]$sb.AppendLine("- Files unchanged:   $($stats.Unchanged)")
[void]$sb.AppendLine("- Errors:            $($stats.Errors)")
[void]$sb.AppendLine("- Albums w/o cover:  $($stats.NoCover)")
[void]$sb.AppendLine("- Unparsed year:     $($stats.UnparsedYear)")
[void]$sb.AppendLine("- Unparsed track #:  $($stats.UnparsedTrack)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Field changes")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- AlbumArtist set:   $($stats.FieldAlbumArtist)")
[void]$sb.AppendLine("- Artist filled:     $($stats.FieldArtist)")
[void]$sb.AppendLine("- Album corrected:   $($stats.FieldAlbum)")
[void]$sb.AppendLine("- Year corrected:    $($stats.FieldYear)")
[void]$sb.AppendLine("- Track # corrected: $($stats.FieldTrack)")
[void]$sb.AppendLine("- Track total set:   $($stats.FieldTrackTotal)")
[void]$sb.AppendLine("- Disc # set:        $($stats.FieldDisc)")
[void]$sb.AppendLine("- Disc total set:    $($stats.FieldDiscTotal)")
[void]$sb.AppendLine("- Title filled:      $($stats.FieldTitle)")
[void]$sb.AppendLine("- Embedded picture:  $($stats.FieldPicture)")
[void]$sb.AppendLine("- ID3v1 stripped:    $($stats.FieldId3v1Strip)")
[void]$sb.AppendLine("")
if ($missingCover.Count -gt 0) {
    [void]$sb.AppendLine("## Albums without cover.jpg")
    [void]$sb.AppendLine("")
    foreach ($p in $missingCover) { [void]$sb.AppendLine("- $p") }
    [void]$sb.AppendLine("")
}
if ($unparsedYear.Count -gt 0) {
    [void]$sb.AppendLine("## Albums where year could not be parsed")
    [void]$sb.AppendLine("")
    foreach ($p in $unparsedYear) { [void]$sb.AppendLine("- $p") }
    [void]$sb.AppendLine("")
}
if ($unparsedTrack.Count -gt 0) {
    [void]$sb.AppendLine("## Files where track # could not be parsed")
    [void]$sb.AppendLine("")
    foreach ($p in $unparsedTrack) { [void]$sb.AppendLine("- $p") }
    [void]$sb.AppendLine("")
}
if ($errors.Count -gt 0) {
    [void]$sb.AppendLine("## TagLibSharp errors")
    [void]$sb.AppendLine("")
    [void]$sb.AppendLine("| Path | Reason |")
    [void]$sb.AppendLine("|---|---|")
    foreach ($e in $errors) {
        [void]$sb.AppendLine("| $($e.Path) | $($e.Reason) |")
    }
    [void]$sb.AppendLine("")
}
Write-UTF8 -Path (Join-Path $script:ReportsPath 'tags.md') -Content $sb.ToString()

Write-Host ""
Write-Host "Tags done."
Write-Host "  Files:     $($stats.Files)"
Write-Host "  Changed:   $($stats.Changed)"
Write-Host "  Unchanged: $($stats.Unchanged)"
Write-Host "  Errors:    $($stats.Errors)"
Write-Host "  Report:    $(Join-Path $script:ReportsPath 'tags.md')"

if (-not $DryRun) {
    Add-HistoryLine -Source 'Normalize-Tags' -Note "tags: $($stats.Files) files, $($stats.Changed) changed, $($stats.Errors) errors$(if($Artist){"; scope=$Artist"})"
}

# Idempotency check
if ($VerifyIdempotent -and -not $DryRun) {
    Write-Host ""
    Write-Host "=== Verifying idempotency (second pass should touch zero files) ==="
    $secondArgs = @{ DryRun = $true }
    if ($Artist) { $secondArgs.Artist = $Artist }
    & $PSCommandPath @secondArgs
    # The second invocation runs in DryRun mode and writes its own report;
    # we count its $stats.Changed via the report or by re-importing.
    # Simplest check: parse the freshly written report.
    $reportPath = Join-Path $script:ReportsPath 'tags.md'
    $reportText = Get-Content -LiteralPath $reportPath -Raw
    if ($reportText -match 'Files changed:\s+(\d+)') {
        $secondChanged = [int]$Matches[1]
        if ($secondChanged -eq 0) {
            Write-Host "Idempotency OK: second pass would change 0 files."
        } else {
            Write-Host "Idempotency FAILED: second pass would change $secondChanged files." -ForegroundColor Red
            exit 1
        }
    }
}
