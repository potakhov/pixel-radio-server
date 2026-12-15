# Extract-EmbeddedArt.ps1: for every album leaf missing cover.jpg, extract the embedded album art from the
# first track. Output as cover.jpg.
[CmdletBinding()] param([switch]$DryRun)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')
. (Join-Path $PSScriptRoot 'lib\Parsers.ps1')

$extracted = 0
$skipped = 0
$failed = New-Object System.Collections.Generic.List[string]

foreach ($a in Get-ArtistFolders) {
    foreach ($leaf in Get-AlbumLeaves -ArtistDir $a) {
        $coverPath = Join-Path $leaf.LeafPath 'cover.jpg'
        if (Test-Path -LiteralPath $coverPath) { $skipped++; continue }

        # Find the first audio file in the album (recurse into CD subfolders)
        $firstTrack = Get-ChildItem -LiteralPath $leaf.LeafPath -Recurse -File -ErrorAction SilentlyContinue |
            Where-Object { $script:AudioExtensions -contains $_.Extension.ToLowerInvariant() } |
            Sort-Object FullName | Select-Object -First 1
        if (-not $firstTrack) {
            $failed.Add("(no audio) $((Get-RelativePath $leaf.LeafPath))")
            continue
        }

        if ($DryRun) {
            Write-Host "WHATIF: $((Get-RelativePath $leaf.LeafPath)) <- $((Get-RelativePath $firstTrack.FullName))"
            continue
        }

        # Probe for an image stream
        $hasArt = (& ffprobe -v error -select_streams v -show_entries stream=codec_name -of default=nw=1:nk=1 -- "$($firstTrack.FullName)" 2>$null)
        if (-not $hasArt) {
            $failed.Add("(no embedded art) $((Get-RelativePath $leaf.LeafPath))")
            continue
        }

        # Extract. Some files embed art as PNG; force JPEG output via -c:v mjpeg.
        $tmp = "$coverPath.tmp"
        & ffmpeg -hide_banner -nostdin -loglevel error -y -i "$($firstTrack.FullName)" `
            -an -vframes 1 -c:v mjpeg -qscale:v 2 -f image2 "$tmp" 2>$null
        if ($LASTEXITCODE -eq 0 -and (Test-Path -LiteralPath $tmp) -and (Get-Item -LiteralPath $tmp).Length -gt 1024) {
            Move-Item -LiteralPath $tmp -Destination $coverPath -Force
            $extracted++
        } else {
            if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp -Force }
            $failed.Add("(extract failed) $((Get-RelativePath $leaf.LeafPath))")
        }
    }
}

$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Embedded album art")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Extracted: $extracted")
[void]$sb.AppendLine("- Already had cover.jpg: $skipped")
[void]$sb.AppendLine("- Failed / no embedded art: $($failed.Count)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Albums with no embedded art (manual review)")
[void]$sb.AppendLine("")
foreach ($p in $failed) { [void]$sb.AppendLine("- $p") }
Write-UTF8 -Path (Join-Path $script:ReportsPath 'embedded-art.md') -Content $sb.ToString()
Write-Host "Done. extracted=$extracted skipped=$skipped failed=$($failed.Count)"
