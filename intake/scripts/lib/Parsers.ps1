# lib/Parsers.ps1: pure functions for album-name parsing and EP/grouping detection.

function Parse-AlbumFolder {
    <#
    Returns a [pscustomobject] with: Matched (bool), Year (int|null), Name (string),
    Rule (int - which rule matched, 1..8), Raw (the input folder name).
    Year/Name reflect rules 1-7 (below). Rule 8 = unparsable.
    #>
    param(
        [Parameter(Mandatory)][string]$FolderName,
        [Parameter(Mandatory)][string]$ArtistName
    )
    $f = $FolderName.Trim()

    # Rule 1: "YYYY (YYYY) - Name"  (original year wins)
    if ($f -match '^(\d{4})\s*\(\d{4}\)\s*-?\s*(.+)$') {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[1]; Name=$Matches[2].Trim(); Rule=1; Raw=$f }
    }
    # Rule 2: "[YYYY] - Name"
    if ($f -match '^\[(\d{4})\]\s*-?\s*(.+)$') {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[1]; Name=$Matches[2].Trim(); Rule=2; Raw=$f }
    }
    # Rule 3: "YYYY - Name"
    if ($f -match '^(\d{4})\s*-\s*(.+)$') {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[1]; Name=$Matches[2].Trim(); Rule=3; Raw=$f }
    }
    # Rule 4: "YYYY Name"  (already target shape)
    if ($f -match '^(\d{4})\s+(.+)$') {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[1]; Name=$Matches[2].Trim(); Rule=4; Raw=$f }
    }
    # Rule 5: "<Artist> - YYYY - Name"  (artist prefix must match exactly)
    $artistEsc = [regex]::Escape($ArtistName)
    if ($f -match "^$artistEsc\s-\s(\d{4})\s-\s(.+)$") {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[1]; Name=$Matches[2].Trim(); Rule=5; Raw=$f }
    }
    # Rule 6: "<Artist> - Name (YYYY)"
    if ($f -match "^$artistEsc\s-\s(.+)\s\((\d{4})\)$") {
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[2]; Name=$Matches[1].Trim(); Rule=6; Raw=$f }
    }
    # Rule 7: '[NN. ]Name (YYYY)[ (Edition)...]'  (leading index optional; artist-agnostic)
    #         Checked after rule 6 so artist-prefixed forms keep their own rule.
    if ($f -match '^(?:\d{1,3}[.)]\s*)?(.+?)\s*\(((?:19|20)\d{2})\)\s*((?:\([^()]+\)\s*)*)$') {
        $nm   = $Matches[1].Trim()
        $tail = $Matches[3].Trim()
        if ($tail) { $nm = "$nm $tail" }
        return [pscustomobject]@{ Matched=$true; Year=[int]$Matches[2]; Name=$nm; Rule=7; Raw=$f }
    }
    # Rule 8: unparsable
    return [pscustomobject]@{ Matched=$false; Year=$null; Name=$f; Rule=8; Raw=$f }
}

function Split-ArtistAlbumFolder {
    <#
    Split a flat '<Artist> - <Album>' intake folder name (an album dropped at the
    top of the intake with no artist wrapper). Returns a [pscustomobject] with:
    Artist, Album (the remainder, for Parse-AlbumFolder), Known (bool) - or $null
    when no artist can be taken off the name.
      - A known artist (a folder in the library) followed by a dash separator wins,
        longest first, case-insensitively, using its live spelling - so
        'Dark Tranquillity - X' never splits as 'Dark'.
      - Otherwise the name splits on the first ' - ' (en/em dash too).
      - A 4-digit left side is a year, not an artist ('2026 - Name'): $null.
    #>
    param(
        [Parameter(Mandatory)][string]$FolderName,
        [string[]]$KnownArtists = @()
    )
    $f   = $FolderName.Trim()
    $sep = '\s+[-\u2013\u2014]\s+'
    foreach ($a in ($KnownArtists | Sort-Object Length -Descending)) {
        if ($f -match "^$([regex]::Escape($a))$sep(.+)$") {
            return [pscustomobject]@{ Artist=$a; Album=$Matches[1].Trim(); Known=$true }
        }
    }
    if ($f -match "^(.+?)$sep(.+)$") {
        $artist = $Matches[1].Trim()
        if ($artist -match '^\d{4}$') { return $null }
        return [pscustomobject]@{ Artist=$artist; Album=$Matches[2].Trim(); Known=$false }
    }
    return $null
}

function Normalize-EditionSuffix {
    <#
    Apply edition-suffix normalization rules (§4c) to an album NAME (year already
    extracted upstream). Returns the cleaned name.
      - Trailing [X] groups become (X)
      - Inside trailing (...) groups: Title Case words, connectors lowercased
        except at start
      - Internal multi-spaces collapsed
    #>
    param([Parameter(Mandatory, ValueFromPipeline=$true)][string]$Name)
    $s = $Name

    # 1) Convert trailing [X] segments to (X). We greedy-match every trailing
    #    bracketed group separated only by whitespace.
    while ($s -match '^(.*?)\s*\[([^\[\]]+)\](\s*(?:\([^()]+\)|\[[^\[\]]+\])*)$') {
        $head = $Matches[1].TrimEnd()
        $body = $Matches[2]
        $tail = $Matches[3]
        $s = "$head ($body)$tail"
    }

    # 2) Title-case content of each trailing (...) group.
    $connectors = @('of','and','the','&','x','vs','feat','ft')
    $titleCaseGroup = {
        param($g)
        $words = [System.Text.RegularExpressions.Regex]::Split($g, '(\s+)')
        $wordIndex = 0
        for ($i = 0; $i -lt $words.Length; $i++) {
            $w = $words[$i]
            if ($w -match '^\s+$') { continue }
            $lower = $w.ToLowerInvariant()
            if ($wordIndex -gt 0 -and $connectors -contains $lower) {
                $words[$i] = $lower
            } else {
                # Preserve all-uppercase tokens of length <=4 (XV, CD, EP, LP, RSD, etc.)
                if ($w.Length -le 4 -and $w -cmatch '^[A-Z0-9]+$') {
                    $words[$i] = $w
                } else {
                    $words[$i] = [System.Globalization.CultureInfo]::InvariantCulture.TextInfo.ToTitleCase($lower)
                }
            }
            $wordIndex++
        }
        -join $words
    }

    # Repeatedly find the last trailing (group) and rewrite it
    $pattern = '^(.*?)(\s*)\(([^()]+)\)(\s*(?:\([^()]+\))*)$'
    $prev = ''
    while ($s -ne $prev) {
        $prev = $s
        if ($s -match $pattern) {
            $head = $Matches[1]
            $sep  = $Matches[2]
            $body = & $titleCaseGroup $Matches[3]
            $tail = $Matches[4]
            $candidate = "$head$sep($body)$tail"
            if ($candidate -eq $s) { break }
            $s = $candidate
        } else {
            break
        }
    }

    # 3) Collapse internal multi-spaces, trim
    $s = ($s -replace '\s+', ' ').Trim()
    return $s
}

function Test-IsEpSingleFolder {
    <#
    True if the folder name has a trailing  [Single] / (Single) / [EP] / (EP) tag.
    Case-insensitive; anchored on \s[\[(] so embedded "EP" letters in album titles
    do not match.
    #>
    param([Parameter(Mandatory)][string]$FolderName)
    return ($FolderName -match '(?i)\s[\[(](?:EP|Single)[\])]\s*$')
}

function Test-IsGroupingFolder {
    <#
    True if the folder name is a grouping subfolder under an artist root.
    Matches:
      - Numeric-prefixed:  "01. Studio Albums", "02. EPs", "02. Singles & EPs", "02. EP",
                           "03. Compilations", "04. Live Albums", "04. Lives", "05. Demos",
                           "06. Promos", "03. Remastered Albums", etc.
      - Unnumbered:        "Albums"  (handles "Dark the Suns\Albums\")
    If -Kind 'eps' is passed, returns a [pscustomobject] with both IsGrouping and
    IsEpGrouping flags (true only when the contents are singles/EPs and the whole
    folder holds singles and EPs).
    #>
    param(
        [Parameter(Mandatory)][string]$FolderName,
        [ValidateSet('any','eps')][string]$Kind = 'any'
    )
    $isNumbered   = $FolderName -match '^\d+\.\s*.+$'
    $isAlbums     = $FolderName -ceq 'Albums'
    $isUnnumberedGrouping = $FolderName -match '^(?i)(Singles?|EPs?|Singles?\s*&\s*EPs?|Compilations?|Demos?|Promos?|Live Albums?|Lives|Reissues?|Remastered Albums?|Studio Albums?)$'
    $isGrouping   = $isNumbered -or $isAlbums -or $isUnnumberedGrouping
    $isEpGrouping = ($FolderName -match '^(?i)\d+\.\s*(Singles?|EPs?|Singles?\s*&\s*EPs?)$') -or `
                    ($FolderName -match '^(?i)(Singles?|EPs?|Singles?\s*&\s*EPs?)$')

    if ($Kind -eq 'eps') {
        return [pscustomobject]@{ IsGrouping=$isGrouping; IsEpGrouping=$isEpGrouping }
    }
    return $isGrouping
}

function Classify-AlbumKind {
    <#
    Derives "Album|EP|Single|Live|Compilation|Demo|Other" from an album folder name
    and (optionally) its parent grouping folder. Used by the catalog and the trim.
    #>
    param(
        [Parameter(Mandatory)][string]$FolderName,
        [string]$ParentGrouping = ''
    )
    if (Test-IsEpSingleFolder $FolderName) {
        if ($FolderName -match '(?i)\(Single\)|\[Single\]') { return 'Single' }
        return 'EP'
    }
    if ($ParentGrouping) {
        switch -Regex ($ParentGrouping) {
            '(?i)Singles?\s*&\s*EPs?' { return 'EP' }
            '(?i)^\d+\.\s*Singles?$'  { return 'Single' }
            '(?i)^\d+\.\s*EPs?$'      { return 'EP' }
            '(?i)Compilations?'       { return 'Compilation' }
            '(?i)Live'                { return 'Live' }
            '(?i)Demos?'              { return 'Demo' }
            '(?i)Promos?'             { return 'Other' }
        }
    }
    if ($FolderName -match '(?i)\(Live\)|\[Live\]') { return 'Live' }
    if ($FolderName -match '(?i)\(Demo\)|\[Demo\]') { return 'Demo' }
    return 'Album'
}
