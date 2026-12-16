# Fetch the pinned Windows payload for CI and release builds on any pwsh host.
param([Parameter(Mandatory)][string]$Destination)
$ErrorActionPreference = 'Stop'
$archiveName = 'ripgrep-16.0.0-x86_64-pc-windows-msvc'
$zipHash = 'F418AE83E63046A94A7B5F3A44BF3A169F66E689164856ECEE02547131C73931'
$exeHash = 'A140AC0EC5346E6AA59E13BDB09F001237632BAFCEDE54C13B885E08EFCECF64'
New-Item -ItemType Directory -Force -Path $Destination | Out-Null
$Destination = (Resolve-Path -LiteralPath $Destination).Path
$zip = Join-Path $Destination "$archiveName.zip"
$exe = Join-Path $Destination 'rg.exe'
Invoke-WebRequest -Uri "https://github.com/BurntSushi/ripgrep/releases/download/16.0.0/$archiveName.zip" -OutFile $zip
if ((Get-FileHash -LiteralPath $zip).Hash -ne $zipHash) { throw 'Unexpected ripgrep archive checksum' }
$archive = [IO.Compression.ZipFile]::OpenRead($zip)
try {
    $entry = $archive.GetEntry("$archiveName/rg.exe")
    if (!$entry) { throw 'Missing ripgrep payload' }
    [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $exe, $true)
} finally {
    $archive.Dispose()
}
if ((Get-FileHash -LiteralPath $exe).Hash -ne $exeHash) { throw 'Unexpected rg.exe checksum' }
