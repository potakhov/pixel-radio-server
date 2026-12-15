# Convert-Lossless.ps1: converts FLAC and ALAC m4a files to MP3 (LAME V0). Originals
# move to .quarantine/replaced-lossless/ after a successful conversion.
[CmdletBinding()]
param(
    [int]$BatchSize = 50,
    [switch]$DryRun,
    [switch]$ScanCodecsOnly
)
. (Join-Path $PSScriptRoot 'lib\Common.ps1')

foreach ($t in 'ffmpeg','ffprobe') {
    if (-not (Get-Command $t -ErrorAction SilentlyContinue)) { throw "$t not on PATH" }
}

if ((Get-LibraryFreeGB) -lt 5) { throw "Free space below 5 GB on $($script:LibraryRoot). Aborting." }

[void][IO.Directory]::CreateDirectory($script:ReportsPath)   # Export-Csv makes no folders
$codecCachePath = Join-Path $script:ReportsPath 'm4a-codecs.csv'
$logPath        = Join-Path $script:ReportsPath 'conversion-log.csv'

Write-Host "Scanning for lossless audio..."
$flacs = New-Object System.Collections.Generic.List[System.IO.FileInfo]
$m4as  = New-Object System.Collections.Generic.List[System.IO.FileInfo]
foreach ($a in Get-ArtistFolders) {
    Get-ChildItem -LiteralPath $a.FullName -Recurse -File -Filter '*.flac' -ErrorAction SilentlyContinue | ForEach-Object { $flacs.Add($_) }
    Get-ChildItem -LiteralPath $a.FullName -Recurse -File -Filter '*.m4a'  -ErrorAction SilentlyContinue | ForEach-Object { $m4as.Add($_) }
}

$cache = @{}
if (Test-Path -LiteralPath $codecCachePath) {
    Import-Csv -LiteralPath $codecCachePath | ForEach-Object { $cache[$_.path] = $_.codec }
}
$alac = New-Object System.Collections.Generic.List[System.IO.FileInfo]
$progress = 0
foreach ($f in $m4as) {
    $progress++
    if (-not $cache.ContainsKey($f.FullName)) {
        $codec = (& ffprobe -v error -select_streams a:0 -show_entries stream=codec_name -of default=nw=1:nk=1 -- "$($f.FullName)" 2>$null)
        $cache[$f.FullName] = $codec
        if (($progress % 100) -eq 0) { Write-Host "  ffprobed $progress / $($m4as.Count) m4a files..." }
    }
    if ($cache[$f.FullName] -eq 'alac') { $alac.Add($f) }
}

$cache.GetEnumerator() | ForEach-Object {
    [pscustomobject]@{ path=$_.Key; codec=$_.Value }
} | Export-Csv -LiteralPath $codecCachePath -NoTypeInformation -Encoding utf8

Write-Host ("FLAC files:   {0}" -f $flacs.Count)
Write-Host ("m4a (total):  {0}" -f $m4as.Count)
Write-Host ("m4a (ALAC):   {0}" -f $alac.Count)
Write-Host ("m4a (AAC):    {0}" -f ($m4as.Count - $alac.Count))

if ($ScanCodecsOnly) {
    Write-Host "ScanCodecsOnly: stopping after codec scan."
    return
}

$work = @($flacs) + @($alac)
$totalBytes = ($work | Measure-Object Length -Sum).Sum
Write-Host ("Total work: {0} files, {1} GB" -f $work.Count, [math]::Round($totalBytes/1GB,2))

if ($DryRun) {
    Write-Host "DryRun: not converting. First 10 candidates:"
    $work | Select-Object -First 10 | ForEach-Object { "  $($_.FullName)" }
    return
}

$done = @{}
if (Test-Path -LiteralPath $logPath) {
    Import-Csv -LiteralPath $logPath | Where-Object { $_.status -in 'ok','mp3-already-present' } |
        ForEach-Object { $done[$_.path] = $true }
    Write-Host "Resuming: $($done.Count) files already processed."
}

$savedBytes = 0
$failures   = 0
$startTime  = Get-Date
$processed  = 0
$batchIdx   = 0
$logExists  = Test-Path -LiteralPath $logPath

foreach ($f in $work) {
    if ($done.ContainsKey($f.FullName)) { continue }

    $dir   = $f.DirectoryName
    $base  = [IO.Path]::GetFileNameWithoutExtension($f.Name)
    $final = Join-Path $dir "$base.mp3"
    $tmp   = "$final.tmp"
    $srcCodec = if ($f.Extension -eq '.flac') { 'flac' } else { 'alac' }

    if (Test-Path -LiteralPath $final) {
        $row = [pscustomobject]@{ path=$f.FullName; original_codec=$srcCodec; original_size=$f.Length; new_size=$null; ratio=$null; status='mp3-already-present'; duration_s=$null; ffmpeg_exit=$null }
        if (-not $logExists) { $row | Export-Csv -LiteralPath $logPath -NoTypeInformation -Encoding utf8; $logExists = $true }
        else                 { $row | Export-Csv -LiteralPath $logPath -NoTypeInformation -Encoding utf8 -Append }
        continue
    }

    if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp -Force }

    $t0 = Get-Date
    & ffmpeg -hide_banner -nostdin -loglevel error -y `
        -i "$($f.FullName)" `
        -map 0:a:0 -map 0:v? -c:v copy -disposition:v attached_pic `
        -map_metadata 0 -id3v2_version 3 `
        -codec:a libmp3lame -q:a 0 `
        -f mp3 `
        "$tmp" 2>$null
    $exit = $LASTEXITCODE
    $dt = [math]::Round(((Get-Date) - $t0).TotalSeconds, 1)

    $ok = $false
    if ($exit -eq 0 -and (Test-Path -LiteralPath $tmp)) {
        # A whole MP3: the right codec and as long as its source (within 1 s or 1 %). No size floor: a short
        # interlude makes a small file, and a truncated conversion can be a big one.
        $probedCodec = (& ffprobe -v error -select_streams a:0 -show_entries stream=codec_name -of default=nw=1:nk=1 -- "$tmp" 2>$null)
        $durOut = 0.0; $durSrc = 0.0
        [void][double]::TryParse((& ffprobe -v error -show_entries format=duration -of default=nw=1:nk=1 -- "$tmp" 2>$null), [Globalization.NumberStyles]::Float, [cultureinfo]::InvariantCulture, [ref]$durOut)
        [void][double]::TryParse((& ffprobe -v error -show_entries format=duration -of default=nw=1:nk=1 -- "$($f.FullName)" 2>$null), [Globalization.NumberStyles]::Float, [cultureinfo]::InvariantCulture, [ref]$durSrc)
        if ($probedCodec -eq 'mp3' -and $durOut -gt 0 -and [math]::Abs($durOut - $durSrc) -le [math]::Max(1.0, 0.01 * $durSrc)) { $ok = $true }
    }

    if ($ok) {
        Rename-Item -LiteralPath $tmp -NewName "$base.mp3" -Force
        $newSize = (Get-Item -LiteralPath $final).Length
        $saved = $f.Length - $newSize
        $savedBytes += $saved
        $qDest = Move-ToQuarantine -SourcePath $f.FullName -Bucket 'replaced-lossless'
        $row = [pscustomobject]@{ path=$f.FullName; original_codec=$srcCodec; original_size=$f.Length; new_size=$newSize; ratio=[math]::Round($newSize/$f.Length,3); status='ok'; duration_s=$dt; ffmpeg_exit=$exit }
    } else {
        $failures++
        $row = [pscustomobject]@{ path=$f.FullName; original_codec=$srcCodec; original_size=$f.Length; new_size=$null; ratio=$null; status='failed'; duration_s=$dt; ffmpeg_exit=$exit }
    }
    if (-not $logExists) { $row | Export-Csv -LiteralPath $logPath -NoTypeInformation -Encoding utf8; $logExists = $true }
    else                 { $row | Export-Csv -LiteralPath $logPath -NoTypeInformation -Encoding utf8 -Append }

    $processed++
    if (($processed % $BatchSize) -eq 0) {
        $batchIdx++
        $elapsed = (Get-Date) - $startTime
        $rate = if ($elapsed.TotalSeconds -gt 0) { $processed / $elapsed.TotalSeconds } else { 0 }
        $remaining = $work.Count - $done.Count - $processed
        $eta = if ($rate -gt 0) { [TimeSpan]::FromSeconds($remaining / $rate) } else { [TimeSpan]::Zero }
        $freed = [math]::Round($savedBytes / 1GB, 2)
        Write-Host ("[Batch {0}] {1}/{2}  freed {3} GB  ETA {4:hh\:mm\:ss}  failures {5}" -f $batchIdx, $processed, $work.Count, $freed, $eta, $failures)

        if ((Get-LibraryFreeGB) -lt 5) {
            Write-Host "ABORT: free space dropped below 5 GB. Aborting." -ForegroundColor Red
            break
        }
    }
}

Write-Host ("Done. processed={0} failures={1} freed~{2} GB" -f $processed, $failures, [math]::Round($savedBytes/1GB,2))
