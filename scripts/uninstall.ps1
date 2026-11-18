#Requires -Version 7.0
[CmdletBinding()]
param(
    [ValidateNotNullOrEmpty()]
    [string] $InstallDirectory = (Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'Programs\EnvDock'),

    [ValidateNotNullOrEmpty()]
    [string] $StartMenuDirectory = [Environment]::GetFolderPath('Programs')
)

[Console]::OutputEncoding = [Text.Encoding]::UTF8
$OutputEncoding = [Console]::OutputEncoding
$ErrorActionPreference = 'Stop'

& (Join-Path $PSScriptRoot 'install.ps1') -Uninstall -InstallDirectory $InstallDirectory -StartMenuDirectory $StartMenuDirectory
