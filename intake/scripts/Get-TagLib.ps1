# Get-TagLib.ps1: downloads TagLibSharp (LGPL-2.1, https://github.com/mono/taglib-sharp) from NuGet
# into lib/TagLibSharp.dll, for running the scripts from a checkout. The Docker image already has it.
[CmdletBinding()]
param([string]$Version = '2.3.0')
$ErrorActionPreference = 'Stop'
$dest = Join-Path $PSScriptRoot 'lib/TagLibSharp.dll'
$tmp = Join-Path ([IO.Path]::GetTempPath()) "taglibsharp-$Version-$PID"
New-Item -ItemType Directory -Path $tmp -Force | Out-Null
try {
    $pkg = Join-Path $tmp 'taglibsharp.zip'
    Invoke-WebRequest -Uri "https://www.nuget.org/api/v2/package/TagLibSharp/$Version" -OutFile $pkg
    Expand-Archive -LiteralPath $pkg -DestinationPath (Join-Path $tmp 'pkg')
    Copy-Item -LiteralPath (Join-Path $tmp 'pkg/lib/netstandard2.0/TagLibSharp.dll') -Destination $dest -Force
    Write-Host "TagLibSharp $Version -> $dest"
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
}
