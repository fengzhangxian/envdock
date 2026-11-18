[CmdletBinding()]
param(
    [switch]$Run,
    [string]$Go = 'go.exe'
)

[Console]::OutputEncoding = [Text.Encoding]::UTF8
$ErrorActionPreference = 'Stop'

if (-not $Run) {
    throw 'Usage from an already elevated PowerShell 7 terminal: ./integration/accept-windows-service.ps1 -Run [-Go C:\path\to\go.exe]'
}
if (-not $IsWindows) {
    throw 'Windows and PowerShell 7 are required.'
}
$principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'Run this script from an already elevated PowerShell 7 terminal.'
}
$goExe = (Get-Command -Name $Go -CommandType Application | Select-Object -First 1).Source
$previousOptIn = $env:ENVDOCK_RUN_SERVICE_ACCEPTANCE
Push-Location -LiteralPath (Split-Path -Parent $PSScriptRoot)
try {
    $env:ENVDOCK_RUN_SERVICE_ACCEPTANCE = '1'
    & $goExe test -mod=readonly -count=1 -timeout=3m -v ./integration -run '^TestWindowsServiceAcceptance$'
    if ($LASTEXITCODE -ne 0) {
        throw "EnvDock service acceptance exited with code $LASTEXITCODE. See the Go test log for service and cleanup status."
    }
} finally {
    $env:ENVDOCK_RUN_SERVICE_ACCEPTANCE = $previousOptIn
    Pop-Location
}
