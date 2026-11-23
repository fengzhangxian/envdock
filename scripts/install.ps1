#Requires -Version 7.0
[CmdletBinding()]
param(
    [ValidateNotNullOrEmpty()]
    [string] $InstallDirectory = (Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'Programs\EnvDock'),

    [ValidateNotNullOrEmpty()]
    [string] $StartMenuDirectory = [Environment]::GetFolderPath('Programs'),

    [switch] $Uninstall
)

[Console]::OutputEncoding = [Text.Encoding]::UTF8
$OutputEncoding = [Console]::OutputEncoding
$ErrorActionPreference = 'Stop'
if (-not $IsWindows) { throw 'EnvDock setup requires Windows.' }

$InstallDirectory = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($InstallDirectory)
$StartMenuDirectory = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($StartMenuDirectory)
$exePath = Join-Path $InstallDirectory 'EnvDock.exe'
$linkPath = Join-Path $StartMenuDirectory 'EnvDock.lnk'

# Publish the executable last, after every other change that can need a rollback.
$files = @(
    @{ Path = (Join-Path $InstallDirectory 'install.ps1'); Source = (Join-Path $PSScriptRoot 'install.ps1') }
    @{ Path = (Join-Path $InstallDirectory 'uninstall.ps1'); Source = (Join-Path $PSScriptRoot 'uninstall.ps1') }
    @{ Path = $linkPath; Source = $null }
    @{ Path = $exePath; Source = (Join-Path $PSScriptRoot 'EnvDock.exe') }
)

if (-not $Uninstall) {
    foreach ($file in $files) {
        if ($file.Source -and -not [IO.File]::Exists($file.Source)) {
            throw "Package file is missing: $($file.Source). Extract the entire EnvDock ZIP before installing."
        }
    }
    if ($files[-1].Source -eq $exePath) {
        throw 'Extract the EnvDock package to a directory separate from the installation directory.'
    }
}

function Assert-EnvDockClosed {
    foreach ($process in Get-Process -Name EnvDock -ErrorAction SilentlyContinue) {
        # An elevated instance hides its image path; it still holds the workbench,
        # so replacing files underneath it would keep the old build running.
        if (-not $process.Path) {
            throw "EnvDock is running with elevation (PID $($process.Id)). Exit it from the tray and retry."
        }
        if ($process.Path -ne $exePath) { continue }
        # MCP stdio proxies share the executable name but do not host the workbench.
        $commandLine = (Get-CimInstance Win32_Process -Filter "ProcessId=$($process.Id)" -ErrorAction SilentlyContinue).CommandLine
        if ($commandLine -match '(?:^|\s)mcp\s*$') { continue }
        throw "EnvDock is running (PID $($process.Id)). Close EnvDock and retry."
    }
}

$userSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$mutex = [Threading.Mutex]::new($false, "Global\EnvDock.Setup.$userSid")
$ownsMutex = $false
$exeLock = $null
$preserveBackups = $false
try {
    try { $ownsMutex = $mutex.WaitOne(0) }
    catch [Threading.AbandonedMutexException] { $ownsMutex = $true }
    if (-not $ownsMutex) { throw 'EnvDock setup is already running for this user. Retry when it finishes.' }

    foreach ($file in $files) {
        if ([IO.Directory]::Exists($file.Path)) { throw "Expected a file but found a directory: $($file.Path)" }
    }

    Assert-EnvDockClosed
    if ([IO.File]::Exists($exePath)) {
        # Deny new opens for execution or writes while allowing a same-directory rename.
        try { $exeLock = [IO.File]::Open($exePath, 'Open', 'Read', 'Delete') }
        catch [IO.IOException] { throw "EnvDock.exe is in use. Close EnvDock and retry. $($_.Exception.Message)" }
        Assert-EnvDockClosed
    }

    if (-not $Uninstall -or [IO.File]::Exists($linkPath)) {
        $shell = New-Object -ComObject WScript.Shell
        if ([IO.File]::Exists($linkPath) -and $shell.CreateShortcut($linkPath).TargetPath -ne $exePath) {
            throw "The Start menu shortcut already points elsewhere: $linkPath"
        }
    }

    $transactionId = [guid]::NewGuid().ToString('N')
    foreach ($file in $files) {
        $directory = [IO.Path]::GetDirectoryName($file.Path)
        $name = [IO.Path]::GetFileName($file.Path)
        $file.Staged = Join-Path $directory ".envdock-$transactionId-new-$name"
        $file.Backup = Join-Path $directory ".envdock-$transactionId-old-$name"
        if (-not $Uninstall) {
            [void] [IO.Directory]::CreateDirectory($directory)
            if ($file.Source) {
                [IO.File]::Copy($file.Source, $file.Staged)
            }
            else {
                $shortcut = $shell.CreateShortcut($file.Staged)
                $shortcut.TargetPath = $exePath
                $shortcut.WorkingDirectory = $InstallDirectory
                $shortcut.Description = 'EnvDock'
                $shortcut.IconLocation = "$exePath,0"
                $shortcut.Save()
            }
        }
    }

    try {
        foreach ($file in $files) {
            if ([IO.File]::Exists($file.Path)) {
                [IO.File]::Move($file.Path, $file.Backup)
                $file.BackedUp = $true
            }
            if (-not $Uninstall) {
                [IO.File]::Move($file.Staged, $file.Path)
                $file.Published = $true
            }
        }
    }
    catch {
        for ($index = $files.Count - 1; $index -ge 0; $index--) {
            $file = $files[$index]
            try {
                if ($file.Published) { [IO.File]::Delete($file.Path) }
                if ($file.BackedUp) { [IO.File]::Move($file.Backup, $file.Path) }
            }
            catch {
                $preserveBackups = $true
                Write-Warning "Could not restore $($file.Path). Backup path: $($file.Backup). $($_.Exception.Message)"
            }
        }
        throw
    }
}
finally {
    try {
        if ($exeLock) { $exeLock.Dispose() }
        if ($ownsMutex) {
            foreach ($file in $files) {
                $cleanupPaths = @($file.Staged)
                if (-not $preserveBackups) { $cleanupPaths += $file.Backup }
                foreach ($path in $cleanupPaths) {
                    if ($path) {
                        try { [IO.File]::Delete($path) }
                        catch { Write-Warning "Could not remove temporary file $path. $($_.Exception.Message)" }
                    }
                }
            }
        }
    }
    finally {
        if ($ownsMutex) { $mutex.ReleaseMutex() }
        $mutex.Dispose()
    }
}

if ($Uninstall) {
    # The app may own a per-user logon task while autostart is enabled.
    $null = & schtasks.exe /Delete /TN 'EnvDock' /F 2>&1
    Write-Output "EnvDock removed. User data was retained. Installation directory: $InstallDirectory"
}
else { Write-Output "EnvDock installed to $InstallDirectory. Open EnvDock from the Start menu." }
