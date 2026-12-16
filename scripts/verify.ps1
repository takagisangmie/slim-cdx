[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$names = 'PATH', 'GOFLAGS', 'CGO_ENABLED', 'CODEX_ASSETS_DIR', 'CODEX_CLONE_BIN'
$previous = @{}
foreach ($name in $names) { $previous[$name] = [Environment]::GetEnvironmentVariable($name) }
function Invoke-RecordedCheck {
    param([string]$Log, [string]$Description, [scriptblock]$Command)
    Set-Content -LiteralPath $Log -Value $Description -Encoding UTF8
    & $Command 2>&1 | ForEach-Object {
        Add-Content -LiteralPath $Log -Value "$_" -Encoding UTF8
        Write-Output "$_"
    }
    if ($LASTEXITCODE -ne 0) { throw "Check failed, see $Log" }
    Add-Content -LiteralPath $Log -Value 'exit=0' -Encoding UTF8
}
Push-Location (Join-Path $PSScriptRoot '..')
try {
    New-Item -ItemType Directory -Force verification | Out-Null
    $env:GOFLAGS = '-buildvcs=false'
    $env:CGO_ENABLED = '0'
    if (!$env:CODEX_ASSETS_DIR) { $env:CODEX_ASSETS_DIR = (Resolve-Path ..\.assets).Path }
    $env:CODEX_ASSETS_DIR = (Resolve-Path -LiteralPath $env:CODEX_ASSETS_DIR).Path
    $env:CODEX_CLONE_BIN = $null
    $go = (Get-Command go.exe).Source
    Invoke-RecordedCheck 'verification/build.log' 'GOFLAGS=-buildvcs=false CGO_ENABLED=0 .\scripts\build-standalone.ps1' { .\scripts\build-standalone.ps1 }
    Invoke-RecordedCheck 'verification/vet.log' 'go vet ./...' { go vet ./... }
    Invoke-RecordedCheck 'verification/test.log' 'go test -count=1 -v ./...' { go test -count=1 -v ./... }
    $env:CODEX_CLONE_BIN = (Resolve-Path bin/slim-cdx.exe).Path
    $env:PATH = "$env:SystemRoot\System32;$env:SystemRoot\System32\WindowsPowerShell\v1.0"
    $info = "PATH=$env:PATH`nCODEX_CLONE_BIN=$env:CODEX_CLONE_BIN`nCODEX_ASSETS_DIR=$env:CODEX_ASSETS_DIR`n$go test -count=1 -v ./..."
    Invoke-RecordedCheck 'verification/restricted.log' $info { & $go test -count=1 -v ./... }
    foreach ($log in 'verification/test.log', 'verification/restricted.log') {
        $top = @(Select-String -Path $log -Pattern '^--- PASS:').Count
        $sub = @(Select-String -Path $log -Pattern '^\s+--- PASS:').Count
        $skips = @(Select-String -Path $log -Pattern '--- SKIP:').Count
        Write-Output "$log top=$top sub=$sub skipped=$skips"
        if ($skips -or !$top) { throw "Incomplete test run in $log" }
    }
} finally {
    foreach ($name in $names) { [Environment]::SetEnvironmentVariable($name, $previous[$name]) }
    Pop-Location
}
