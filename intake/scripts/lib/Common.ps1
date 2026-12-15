# lib/Common.ps1: shared settings and helpers. Every script dot-sources it:
#   . (Join-Path $PSScriptRoot 'lib\Common.ps1')

# ---------------------------------------------------------------------------
# Interpreter guard. Keep this block ASCII-only so it parses under 5.1.
#
# These scripts are UTF-8 with no BOM and contain non-ASCII characters (em
# dashes in report strings, Cyrillic folder names). Windows PowerShell 5.1
# reads BOM-less files as ANSI and mis-parses them, and its .NET Framework
# runtime cannot load the TagLibSharp assembly that Build-Catalog.ps1 and
# Normalize-Tags.ps1 depend on.
#
# The resulting failure is partial and quiet: album moves and ffmpeg
# conversion still succeed, so the run reports "albums migrated" and looks
# healthy, while artwork normalization, tagging and the catalog have all
# died. Refuse to start rather than half-finish.
# ---------------------------------------------------------------------------
if ($PSVersionTable.PSVersion.Major -lt 7) {
    throw @"
This pipeline requires PowerShell 7+, but is running under $($PSVersionTable.PSEdition) $($PSVersionTable.PSVersion).
Under 5.1 it fails PARTIALLY AND SILENTLY - files move and convert, then
artwork, tagging and the catalog all fail. Re-run with pwsh:

    pwsh -NoProfile -File "<script.ps1>" <args>
"@
}

# ---------------------------------------------------------------------------
# Where things live. Only MUSIC_LIBRARY is required.
#
#   MUSIC_LIBRARY         the music library (the folder Pixel Radio plays from)
#   MUSIC_ROOT            the tree the processing scripts walk instead of the library.
#                         Process-Intake points it at its staging folder while they run,
#                         so they only ever touch the new albums and nothing reading the
#                         library sees half-processed files.
#   MUSIC_INTAKE          where new music is taken from (default <library>/.intake)
#   INTAKE_CATALOG        the catalog (tracks.csv) and the reports (default <library>/.catalog)
#   INTAKE_CATALOG_PREFIX put in front of every path in tracks.csv (default none: paths
#                         are relative to the library). Keep it fixed once a catalog exists:
#                         the incremental re-catalog is keyed on those paths.
#   TAGLIB_PATH           TagLibSharp.dll (default lib/TagLibSharp.dll; Get-TagLib.ps1 fetches it)
#
# Staging and quarantine are always dot-folders inside the library: on the same
# filesystem, so publishing an album is one rename, never a copy.
# ---------------------------------------------------------------------------
if (-not $env:MUSIC_LIBRARY) {
    throw 'Set MUSIC_LIBRARY to your music library folder (for example $env:MUSIC_LIBRARY = ''D:\Music'').'
}
$script:LibraryRoot     = $env:MUSIC_LIBRARY
$script:RootPath        = if ($env:MUSIC_ROOT) { $env:MUSIC_ROOT } else { $script:LibraryRoot }
$script:CatalogPath     = if ($env:INTAKE_CATALOG) { $env:INTAKE_CATALOG } else { Join-Path $script:LibraryRoot '.catalog' }
$script:ReportsPath     = Join-Path $script:CatalogPath 'reports'
$script:CatalogPrefix   = if ($env:INTAKE_CATALOG_PREFIX) { $env:INTAKE_CATALOG_PREFIX } else { '' }
$script:TagLibPath      = if ($env:TAGLIB_PATH) { $env:TAGLIB_PATH } else { Join-Path $PSScriptRoot 'TagLibSharp.dll' }

# Dot-folders are invisible to every walk here (Test-IsSystemFolder), and Pixel
# Radio's scanner skips them too, so nothing in them reaches the catalog or the radio:
#   .intake      manual drops, and whatever an unattended run could not finish
#   .staging     Process-Intake's work area; finished albums are renamed out of it
#   .quarantine  replaced lossless originals, trimmed releases, stray artwork
$script:IntakePath      = if ($env:MUSIC_INTAKE) { $env:MUSIC_INTAKE } else { Join-Path $script:LibraryRoot '.intake' }
$script:StagingPath     = Join-Path $script:LibraryRoot '.staging'
$script:QuarantinePath  = Join-Path $script:LibraryRoot '.quarantine'

# Top-level folder names to skip in every walk (any dot-folder is skipped too).
# A catalog kept inside the library under a plain name is skipped as well.
$script:ExcludedTopLevel = @('System Volume Information','$RECYCLE.BIN','lost+found')
$catalogParent = [System.IO.Path]::GetDirectoryName([System.IO.Path]::GetFullPath($script:CatalogPath).TrimEnd('\', '/'))
if ($catalogParent -and [string]::Equals($catalogParent.TrimEnd('\', '/'), [System.IO.Path]::GetFullPath($script:LibraryRoot).TrimEnd('\', '/'), [System.StringComparison]::OrdinalIgnoreCase)) {
    $script:ExcludedTopLevel += Split-Path -Leaf $script:CatalogPath
}

# Audio extensions handled in catalog / conversion
$script:AudioExtensions = @('.mp3','.m4a','.flac')

# Artist-folder artwork safelist (case-insensitive)
$script:ArtistArtworkSafelist = @(
    'folder.jpg','folder.jpeg','folder.png','folder.webp',
    'backdrop.jpg','backdrop.jpeg','backdrop.png','backdrop.webp',
    'fanart.jpg','fanart.jpeg','fanart.png','fanart.webp',
    'logo.jpg','logo.jpeg','logo.png','logo.webp',
    'clearart.png','clearart.jpg','clearart.webp',
    'banner.jpg','banner.jpeg','banner.png','banner.webp',
    'artist.nfo','artist.xml',
    'theme.mp3','theme.m4a'
)

# Album-folder safelist additions (combined with ArtistArtworkSafelist)
$script:AlbumArtworkSafelist = @(
    'cover.jpg','cover.jpeg','cover.png','cover.webp',
    'back.jpg','back.jpeg','back.png','back.webp',
    'disc.jpg','disc1.jpg','disc2.jpg','disc3.jpg','disc.png'
)

# Artwork/info subfolder names. SINGLE SOURCE OF TRUTH - do not duplicate this
# list in individual scripts. It is consumed by:
#   - Test-IsAlbumLeaf / Get-AlbumLeaves (below): ignored when deciding whether
#     every real subfolder is a "CD N" disc, and skipped when walking.
#   - Normalize-Tags.ps1: same disc/leaf reasoning.
#   - Normalize-AlbumArt.ps1: the set it quarantines.
# These MUST agree. When they drifted, an album whose only non-disc subfolder was
# 'Tech.info' failed the all-subfolders-are-discs test and its CD1/CD2 were
# silently promoted to separate albums, losing the album name and year.
# Matching is case-insensitive ('-contains' is), so list each name once.
# 'Сovers' is Cyrillic С + 'overs' - a real homoglyph seen in the wild, kept
# deliberately alongside the Latin 'Covers'.
$script:PreservedSubfolders = @(
    'Covers','Cover','Сovers','Scans','Scan','Artwork','Booklet','Sleeve',
    'Обложки','Обложка','Сканы',
    'info','tech.info'
)

# Tooling leftovers anywhere in tree
$script:LeftoverGlobs = @('*.~tmp','*.smbdelete*','Thumbs.db','desktop.ini','.DS_Store')

function Import-TagLib {
    # TagLibSharp reads and writes the tags. The Docker image ships it; for a
    # checkout, Get-TagLib.ps1 downloads it from NuGet into lib/.
    if ('TagLib.File' -as [type]) { return }
    if (-not (Test-Path -LiteralPath $script:TagLibPath)) {
        throw "TagLibSharp.dll not found at $($script:TagLibPath). Run Get-TagLib.ps1 once, or set TAGLIB_PATH."
    }
    Add-Type -Path $script:TagLibPath
}

function Get-RelativePath {
    param([Parameter(Mandatory)][string]$Path,
          [string]$Base = $script:RootPath)
    $full = [System.IO.Path]::GetFullPath($Path)
    $base = [System.IO.Path]::GetFullPath($Base).TrimEnd('\', '/') + [System.IO.Path]::DirectorySeparatorChar
    if ($full.StartsWith($base, [System.StringComparison]::OrdinalIgnoreCase)) {
        return $full.Substring($base.Length)
    }
    return $full
}

function ConvertTo-CatalogPath {
    # The form a path takes in tracks.csv: relative to the library, with
    # backslashes on every OS, after INTAKE_CATALOG_PREFIX. The incremental
    # re-catalog is keyed on full_path, so the same file must give the same
    # string whichever machine writes the catalog.
    # -Relative gives the album_path form (Artist\Album), never prefixed.
    param([Parameter(Mandatory)][string]$Path, [switch]$Relative)
    $rel = (Get-RelativePath -Path $Path -Base $script:LibraryRoot) -replace '/', '\'
    if ($Relative) { return $rel }
    return $script:CatalogPrefix + $rel
}

function ConvertFrom-CatalogPath {
    # A path as tracks.csv stores it (full_path or album_path) back to a real path
    # under the library.
    param([Parameter(Mandatory)][string]$CatalogPath)
    $rel = $CatalogPath
    if ($script:CatalogPrefix -and $rel.StartsWith($script:CatalogPrefix, [System.StringComparison]::OrdinalIgnoreCase)) {
        $rel = $rel.Substring($script:CatalogPrefix.Length)
    }
    return Join-Path $script:LibraryRoot ($rel -replace '\\', [System.IO.Path]::DirectorySeparatorChar)
}

function Get-ArtistFolders {
    Get-ChildItem -LiteralPath $script:RootPath -Directory -ErrorAction SilentlyContinue |
        Where-Object { $script:ExcludedTopLevel -notcontains $_.Name -and -not (Test-IsSystemFolder $_.Name) }
}

function Resolve-LiveArtistName {
    # The live spelling of an artist folder, matched case-insensitively, or the
    # name unchanged when the artist is new. On Windows Test-Path already ignores
    # case, but on Linux 'Children of Bodom' would silently become a second
    # artist next to 'Children Of Bodom'.
    param([Parameter(Mandatory)][string]$Name, [string[]]$KnownArtists)
    foreach ($k in $KnownArtists) {
        if ([string]::Equals($k, $Name, [System.StringComparison]::OrdinalIgnoreCase)) { return $k }
    }
    return $Name
}

function Get-LibraryFreeGB {
    # Free space where the library lives. Get-PSDrive only knows drive letters,
    # so elsewhere (and for UNC paths) ask the filesystem directly.
    if ($IsWindows -and $script:LibraryRoot -match '^[A-Za-z]:') {
        $q = (Split-Path -Qualifier $script:LibraryRoot).TrimEnd(':')
        return (Get-PSDrive -Name $q).Free / 1GB
    }
    if ($IsWindows) {
        return [System.IO.DriveInfo]::new([System.IO.Path]::GetPathRoot([System.IO.Path]::GetFullPath($script:LibraryRoot))).AvailableFreeSpace / 1GB
    }
    $kb = (& df -Pk -- $script:LibraryRoot | Select-Object -Last 1) -split '\s+' | Select-Object -Index 3
    return [double]$kb / 1MB
}

function Get-AudioFiles {
    param([Parameter(Mandatory)][string]$Path)
    Get-ChildItem -LiteralPath $Path -File -Recurse -ErrorAction SilentlyContinue |
        Where-Object { $script:AudioExtensions -contains $_.Extension.ToLower() }
}

function Write-UTF8 {
    param([Parameter(Mandatory)][string]$Path,
          [Parameter(Mandatory)][AllowEmptyString()][string]$Content)
    if ([string]::IsNullOrWhiteSpace($Path)) { return }
    $dir = [System.IO.Path]::GetDirectoryName($Path)
    if ($dir -and -not (Test-Path -LiteralPath $dir)) {
        New-Item -ItemType Directory -Path $dir -Force | Out-Null
    }
    [System.IO.File]::WriteAllText($Path, $Content, (New-Object System.Text.UTF8Encoding($false)))
}

function Add-HistoryLine {
    # One line per run in reports/history.md: what each script did, and when.
    param([Parameter(Mandatory)][string]$Source,
          [Parameter(Mandatory)][string]$Note)
    $stamp = Get-Date -Format 'yyyy-MM-dd HH:mm'
    $path  = Join-Path $script:ReportsPath 'history.md'
    if (-not (Test-Path -LiteralPath $script:ReportsPath)) { New-Item -ItemType Directory -Path $script:ReportsPath -Force | Out-Null }
    [System.IO.File]::AppendAllText($path, "[$stamp] $Source - $Note`n", (New-Object System.Text.UTF8Encoding($false)))
}

function Test-IsSystemFolder {
    # Folders that are not music and must be invisible to every walk: dot-folders,
    # and the NAS housekeeping folders '@eaDir' (Synology's indexer metadata, one
    # per media folder), '@Recycle', '#recycle', '#snapshot'. Over SMB the NAS hides
    # them, but over NFS they are plain directories - an '@eaDir' beside 'CD 1' and
    # 'CD 2' made an album fail the all-subfolders-are-discs test, and every disc
    # of ~900 multi-disc albums was catalogued as an album of its own.
    param([Parameter(Mandatory)][string]$Name)
    return $Name.StartsWith('.') -or $Name.StartsWith('@') -or $Name.StartsWith('#')
}

function Test-IsAlbumLeaf {
    # An album leaf is a directory that contains audio files DIRECTLY,
    # OR has any "CD N" / "Disc N" / "Диск N" subdirectories containing audio
    # (with any number of preserved sibling subfolders like Covers/).
    param([Parameter(Mandatory)][string]$Path)
    $direct = Get-ChildItem -LiteralPath $Path -File -ErrorAction SilentlyContinue |
        Where-Object { $script:AudioExtensions -contains $_.Extension.ToLower() }
    if ($direct) { return $true }
    $subs = Get-ChildItem -LiteralPath $Path -Directory -ErrorAction SilentlyContinue |
        Where-Object { -not (Test-IsSystemFolder $_.Name) }
    if (-not $subs) { return $false }
    # Filter out preserved sibling subfolders (Covers, Scans, etc.)
    $real = $subs | Where-Object { $script:PreservedSubfolders -notcontains $_.Name }
    if (-not $real) { return $false }
    $cdLike = $real | Where-Object { $_.Name -match '^(?i)(CD|Disc|Диск)\s*(\d+|[IVX]+|One|Two|Three|Four|Five|Six)\b' }
    if ($cdLike.Count -eq $real.Count -and $cdLike.Count -gt 0) {
        foreach ($cd in $cdLike) {
            $a = Get-ChildItem -LiteralPath $cd.FullName -File -Recurse -ErrorAction SilentlyContinue |
                Where-Object { $script:AudioExtensions -contains $_.Extension.ToLower() } |
                Select-Object -First 1
            if ($a) { return $true }
        }
    }
    return $false
}

function Get-AlbumLeaves {
    # Walks the tree under an artist root and yields PSCustomObjects for every
    # album-leaf directory. Each object has:
    #   Artist, LeafPath, LeafName, GroupingStack (array of folder names from artist
    #   root down to leaf's parent), AllGrouping (bool: every entry in stack is a
    #   grouping folder per Test-IsGroupingFolder).
    # Skips Covers/Scans/Artwork/Booklet folders.
    param([Parameter(Mandatory)][System.IO.DirectoryInfo]$ArtistDir)
    $artistName = $ArtistDir.Name
    $result = New-Object System.Collections.Generic.List[object]
    $stack  = New-Object System.Collections.Generic.Stack[object]
    $stack.Push([pscustomobject]@{ Dir=$ArtistDir; Group=@() })
    while ($stack.Count -gt 0) {
        $entry = $stack.Pop()
        $dir   = $entry.Dir
        $group = $entry.Group
        # Skip preserved subfolders
        if ($script:PreservedSubfolders -contains $dir.Name -and $dir.FullName -ne $ArtistDir.FullName) { continue }
        if (Test-IsAlbumLeaf -Path $dir.FullName) {
            # Don't add the artist root itself as an album leaf even if it (unexpectedly) has audio.
            if ($dir.FullName -eq $ArtistDir.FullName) { continue }
            $allGrouping = $true
            foreach ($g in $group) { if (-not (Test-IsGroupingFolder $g)) { $allGrouping = $false; break } }
            $result.Add([pscustomobject]@{
                Artist        = $artistName
                LeafPath      = $dir.FullName
                LeafName      = $dir.Name
                GroupingStack = @($group)
                AllGrouping   = $allGrouping
            })
            continue
        }
        foreach ($child in Get-ChildItem -LiteralPath $dir.FullName -Directory -ErrorAction SilentlyContinue) {
            if (Test-IsSystemFolder $child.Name) { continue }
            $newGroup = @()
            if ($dir.FullName -ne $ArtistDir.FullName) { $newGroup = @($group) + @($dir.Name) }
            else { $newGroup = $group }
            $stack.Push([pscustomobject]@{ Dir=$child; Group=$newGroup })
        }
    }
    return $result
}

function Move-ToQuarantine {
    # Moves an item (file or directory) under .quarantine/<Bucket>/<path from the
    # walked root>, keeping its place in the artist tree. Creates parent dirs as
    # needed. If the destination already exists, appends a numeric suffix.
    param(
        [Parameter(Mandatory)][string]$SourcePath,
        [Parameter(Mandatory)][ValidateSet('replaced-lossless')][string]$Bucket
    )
    $rel = Get-RelativePath -Path $SourcePath
    $dest = Join-Path (Join-Path $script:QuarantinePath $Bucket) $rel
    $destParent = [System.IO.Path]::GetDirectoryName($dest)
    if ($destParent -and -not (Test-Path -LiteralPath $destParent)) {
        New-Item -ItemType Directory -Path $destParent -Force | Out-Null
    }
    if (Test-Path -LiteralPath $dest) {
        $i = 1
        do {
            $candidate = "$dest.dup$i"
            $i++
        } while (Test-Path -LiteralPath $candidate)
        $dest = $candidate
    }
    Move-Item -LiteralPath $SourcePath -Destination $dest -Force
    return $dest
}
