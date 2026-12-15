# lib/Trim.ps1: pure functions behind Trim-Intake.ps1: what a release is, and which
# of its songs another release already has. The policy:
#   - several editions of one album: keep the most complete; an edition whose
#     songs are all on it goes
#   - live albums: all go
#   - compilations, splits, demos, promos: go when every song is on a kept album
#   - singles and EPs: go when every song is on an album; the rest stay only if
#     popular (ListenBrainz listeners, against the artist's own audience;
#     lib/Popularity.ps1)
#
# A song is (base title, version class): 'Song (Live in Moscow)' is ('song',
# 'live'), 'Song (2009 Remaster)' is ('song', 'studio'). Titles that differ only
# in spelling still match when they are nearly identical, the same class and
# within 3 s of each other (Test-SameSong).

$script:TrimDisc  = '\s*\((?:CD|Disc|Disk)\s*\d+\)'
$script:TrimParen = '\s*[\(\[][^)\]]*[\)\]]'
# ' and its look-alikes. Built from code points: PowerShell reads a typographic
# apostrophe (U+2019) in source as a quote mark.
$script:TrimApostrophes = "['" + [char]0x2019 + '`' + [char]0x00B4 + ']'

# Parenthesized parts of a title that don't make it a different recording.
$script:TrimNeutral = '^(bonus( track)?|remaster(ed)?( \d{4})?|\d{4} remaster(ed)?|\d{4}( version| mix| remix| recording)?|' +
    'album version|single version|radio edit|radio version|single edit|edit|explicit|clean|' +
    'original|mono|stereo|re-?recorded|rerecorded|remastered version|\d{4} remastered version|' +
    'hidden track|feat\..*|ft\..*|with .*|bonus|japan(ese)? bonus( track)?|digital bonus( track)?|' +
    '(\d+(st|nd|rd|th) anniversary )?(new )?mix( \d{4})?|\d{4} (new )?mix|new mix)$'

# Version classes, first match wins.
$script:TrimClasses = @(
    @{ Name = 'live';         Rx = '\blive\b|\bконцерт' }
    @{ Name = 'demo';         Rx = '\bdemo\b|\b\d-track\b|rehearsal|outtake|cassette' }
    @{ Name = 'instrumental'; Rx = 'instrumental|инструментал|karaoke|a cappella' }
    @{ Name = 'acoustic';     Rx = 'acoustic|unplugged|piano version|акусти' }
    @{ Name = 'orchestral';   Rx = 'orchestr|symphonic version' }
    @{ Name = 'remix';        Rx = 'remix|\bmix\b|\brmx\b|\bdub\b' }
    @{ Name = 'cover';        Rx = '\bcover\b' }
)

function ConvertTo-FoldedText {
    # Lower case, no accents or apostrophes, punctuation to single spaces:
    # "Don't Fear (The Reaper)" and "Dont fear - the reaper" fold alike.
    param([AllowEmptyString()][string]$Text)
    $s = $Text -replace $script:TrimApostrophes, ''
    # full case folding where it matters here: Weiß = weiss, final sigma = sigma
    $s = $s.ToLowerInvariant().Replace([string][char]0x00DF, 'ss').Replace([char]0x03C2, [char]0x03C3)
    $s = $s.Normalize([Text.NormalizationForm]::FormKD)
    $sb = [Text.StringBuilder]::new($s.Length)
    foreach ($c in $s.ToCharArray()) {
        if ([Globalization.CharUnicodeInfo]::GetUnicodeCategory($c) -ne [Globalization.UnicodeCategory]::NonSpacingMark) {
            [void]$sb.Append($c)
        }
    }
    $s = $sb.ToString().Replace('ё', 'е').Replace('&', 'and')
    return ($s -replace '[^\w]+', ' ').Trim()
}

function Get-TrackTitle {
    # The title part of an 'NN - Title' file name, as the catalog records it.
    param([Parameter(Mandatory)][string]$BaseName)
    if ($BaseName -match '^(\d+)[\s\.\-_]+(.+)$') { return $Matches[2].Trim() }
    return $BaseName
}

function Get-SongKey {
    # (base title, version class) for a track title. $AlbumClass is the class a
    # whole release gives its tracks (an instrumental album, a live album).
    param([Parameter(Mandatory)][AllowEmptyString()][string]$Title, [string]$AlbumClass)
    $parts = @([regex]::Matches($Title, '[\(\[]([^)\]]*)[\)\]]') | ForEach-Object { $_.Groups[1].Value })
    $dash = [regex]::Match($Title, '\s[-–]\s([^-–]*(?:remaster|version|mix|edit|live|demo|instrumental|acoustic)[^-–]*)$', 'IgnoreCase')
    if ($dash.Success) {
        $parts += $dash.Groups[1].Value
        $Title = $Title.Substring(0, $dash.Index)
    }
    $base = ConvertTo-FoldedText ($Title -replace $script:TrimParen, '')
    if (-not $base) { $base = ConvertTo-FoldedText $Title }
    $cls = $null
    foreach ($p in $parts) {
        $f = $p.ToLowerInvariant().Trim()
        if ($f -match $script:TrimNeutral) { continue }
        $hit = $null
        foreach ($c in $script:TrimClasses) { if ($f -match $c.Rx) { $hit = $c.Name; break } }
        if ($hit) {
            if (-not $cls) { $cls = $hit }
        } elseif (-not $cls -and $f -notmatch '^(part|pt\.?|ч\.|часть)\s' -and $f -notmatch '^[ivx\d]+$') {
            $base = "$base [$(ConvertTo-FoldedText $p)]"   # a subtitle, not a version: part of the name
        }
    }
    if (-not $cls) { $cls = if ($AlbumClass) { $AlbumClass } else { 'studio' } }
    return [pscustomobject]@{ Base = $base; Cls = $cls; Key = "$base|$cls" }
}

function Get-ReleaseType {
    # live | compilation | demo | single | ep | album, from the album name and
    # the catalog's album_kind (Classify-AlbumKind).
    param([Parameter(Mandatory)][string]$Name, [string]$Kind)
    $n = $Name.ToLowerInvariant()
    if ($Kind -eq 'Live' -or $n -match '\(live\b|\blive (at|in|from)\b|\blive\)') { return 'live' }
    if ($n -match '\((compilation|split)\)|\bbest of\b|greatest hits|\banthology\b|\bthe very best\b') { return 'compilation' }
    if ($Kind -eq 'Demo' -or $n -match '\((demo|promo)\)') { return 'demo' }
    if ($Kind -eq 'Single' -or $n.Contains('(single)')) { return 'single' }
    if ($Kind -eq 'EP' -or $n.Contains('(ep)')) { return 'ep' }
    return 'album'
}

function Get-AlbumClass {
    # The version class a whole release gives its tracks, or $null.
    param([Parameter(Mandatory)][string]$Name)
    $n = $Name.ToLowerInvariant()
    if ($n -match 'instrumental|инструментал') { return 'instrumental' }
    if ($n -match 'acoustic|unplugged|акусти') { return 'acoustic' }
    if ($n -match 'orchestr') { return 'orchestral' }
    return $null
}

function Get-EditionName {
    # One edition across its disc parts: 'X (Deluxe) (CD2)' -> 'X (Deluxe)'.
    param([Parameter(Mandatory)][string]$Name)
    return ($Name -replace $script:TrimDisc, '').Trim()
}

function Get-EditionBase {
    # What every edition of one album shares: 'X (Deluxe)' and 'X (Vinyl)' -> 'x'.
    param([Parameter(Mandatory)][string]$Name)
    $e = Get-EditionName $Name
    $b = ConvertTo-FoldedText ($e -replace $script:TrimParen, '')
    if (-not $b) { $b = ConvertTo-FoldedText $e }
    return $b
}

function Get-MatchingCharacters {
    # Ratcliff/Obershelp: the longest common substring, then the same on each
    # side of it (what Python's difflib.SequenceMatcher counts).
    param([string]$A, [string]$B)
    if (-not $A -or -not $B) { return 0 }
    $best = 0; $ai = 0; $bi = 0
    $prev = [int[]]::new($B.Length + 1)
    for ($i = 1; $i -le $A.Length; $i++) {
        $cur = [int[]]::new($B.Length + 1)
        for ($j = 1; $j -le $B.Length; $j++) {
            if ($A[$i - 1] -ceq $B[$j - 1]) {
                $cur[$j] = $prev[$j - 1] + 1
                if ($cur[$j] -gt $best) { $best = $cur[$j]; $ai = $i - $best; $bi = $j - $best }
            }
        }
        $prev = $cur
    }
    if ($best -eq 0) { return 0 }
    return $best + (Get-MatchingCharacters $A.Substring(0, $ai) $B.Substring(0, $bi)) +
        (Get-MatchingCharacters $A.Substring($ai + $best) $B.Substring($bi + $best))
}

function Get-TitleSimilarity {
    # 0..1, like difflib.SequenceMatcher(None, a, b).ratio().
    param([string]$A, [string]$B)
    $total = $A.Length + $B.Length
    if ($total -eq 0) { return 1.0 }
    return 2.0 * (Get-MatchingCharacters $A $B) / $total
}

function Test-SameSong {
    # Spelled differently but the same recording: same class, near-identical
    # title (>= 0.85) and durations within 3 s. $Duration is a scriptblock that
    # returns a track's length in seconds (0 when unknown); it is only called
    # once the titles are close, so the file is opened only then.
    param([Parameter(Mandatory)]$T, [Parameter(Mandatory)]$U, [Parameter(Mandatory)][scriptblock]$Duration)
    if ($T.Cls -ne $U.Cls) { return $false }
    $la = $T.Base.Length; $lb = $U.Base.Length
    if ($la + $lb -eq 0 -or 2.0 * [math]::Min($la, $lb) / ($la + $lb) -lt 0.85) { return $false }
    if ((Get-TitleSimilarity $T.Base $U.Base) -lt 0.85) { return $false }
    $dt = & $Duration $T; $du = & $Duration $U
    return ($dt -gt 0 -and $du -gt 0 -and [math]::Abs($dt - $du) -le 3)
}
