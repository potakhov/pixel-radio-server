# Rename-Tracks.ps1: normalizes every audio filename to "NN - Title.ext" (NN is track number).
# - Accepts inputs like "NN. Title", "NN Title", "NN - Artist - Title", "N. Title"
# - Pads single-digit numbers to 2 digits
# - Strips artist prefix when it matches the parent artist folder
# - Files without a leading number are reported (no rename)
# - Collisions reported, never overwritten
[CmdletBinding()] param([switch]$DryRun)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')

$applied   = New-Object System.Collections.Generic.List[object]
$skipped   = New-Object System.Collections.Generic.List[object]
$collisions = New-Object System.Collections.Generic.List[object]

function Normalize-TrackName {
    param([string]$BaseName, [string]$ArtistName)
    # Match: leading number, then exactly one separator group, then the title.
    if ($BaseName -notmatch '^\s*(\d{1,3})(?:\.\s+|\s+-\s+|-\s+|\s+|_)(.+)$') {
        return $null
    }
    $num   = $Matches[1]
    $rest  = $Matches[2].Trim()
    if (-not $rest) { return $null }
    # Strip leading artist-name prefix if present and matches exactly (case-insensitive)
    $artistEsc = [regex]::Escape($ArtistName)
    if ($rest -match "^(?i)$artistEsc\s*-\s*(.+)$") {
        $rest = $Matches[1].Trim()
    }
    # Pad number to at least 2 digits
    if ($num.Length -lt 2) { $num = $num.PadLeft(2,'0') }
    return "$num - $rest"
}

foreach ($a in Get-ArtistFolders) {
    Write-Host "Renaming: $($a.Name)"
    Get-ChildItem -LiteralPath $a.FullName -Recurse -File -ErrorAction SilentlyContinue | ForEach-Object {
        $f = $_
        if ($script:AudioExtensions -notcontains $f.Extension.ToLowerInvariant()) { return }
        $base = [IO.Path]::GetFileNameWithoutExtension($f.Name)
        $ext  = $f.Extension
        $new  = Normalize-TrackName -BaseName $base -ArtistName $a.Name
        if (-not $new) {
            $skipped.Add([pscustomobject]@{ Path=$f.FullName; Reason='no parseable track number' })
            return
        }
        $newName = "$new$ext"
        if ($newName -ceq $f.Name) { return }   # already correct (case-sensitive compare)
        $destPath = Join-Path $f.DirectoryName $newName
        if (Test-Path -LiteralPath $destPath) {
            # Allow no-op (case-only rename) by checking case
            if ($destPath -ieq $f.FullName -and $destPath -cne $f.FullName) {
                # case-only — handle via temp swap
                if ($DryRun) { Write-Host "WHATIF case-rename: $($f.Name) -> $newName"; return }
                $tmp = Join-Path $f.DirectoryName ("$base.__tmprename$ext")
                Rename-Item -LiteralPath $f.FullName -NewName ("$base.__tmprename$ext") -Force
                Rename-Item -LiteralPath $tmp -NewName $newName -Force
                $applied.Add([pscustomobject]@{ Source=$f.FullName; NewName=$newName })
                return
            }
            $collisions.Add([pscustomobject]@{ Source=$f.FullName; Target=$destPath; Reason='target exists' })
            return
        }
        if ($DryRun) {
            Write-Host "WHATIF: $($f.Name) -> $newName"
            return
        }
        try {
            Rename-Item -LiteralPath $f.FullName -NewName $newName -Force
            $applied.Add([pscustomobject]@{ Source=$f.FullName; NewName=$newName })
        } catch {
            $collisions.Add([pscustomobject]@{ Source=$f.FullName; Target=$destPath; Reason="error: $_" })
        }
    }
}

# Report
$sb = [System.Text.StringBuilder]::new()
[void]$sb.AppendLine("# Track file names")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("Generated: $(Get-Date -Format 'yyyy-MM-dd HH:mm')")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- Renamed: $($applied.Count)")
[void]$sb.AppendLine("- Skipped (no parseable number): $($skipped.Count)")
[void]$sb.AppendLine("- Collisions: $($collisions.Count)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Skipped (manual review)")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Path | Reason |")
[void]$sb.AppendLine("|---|---|")
foreach ($s in $skipped) { [void]$sb.AppendLine("| $((Get-RelativePath $s.Path)) | $($s.Reason) |") }
[void]$sb.AppendLine("")
[void]$sb.AppendLine("## Collisions")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("| Source | Target | Reason |")
[void]$sb.AppendLine("|---|---|---|")
foreach ($c in $collisions) { [void]$sb.AppendLine("| $((Get-RelativePath $c.Source)) | $((Get-RelativePath $c.Target)) | $($c.Reason) |") }

Write-UTF8 -Path (Join-Path $script:ReportsPath 'rename-tracks.md') -Content $sb.ToString()
Write-Host "Done. Renamed=$($applied.Count) Skipped=$($skipped.Count) Collisions=$($collisions.Count)"
