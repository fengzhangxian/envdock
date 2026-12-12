#Requires -Version 7.0
[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidateNotNullOrEmpty()]
    [string]$OutputDirectory,

    [ValidateNotNullOrEmpty()]
    [string]$GoExe = 'go.exe',

    [ValidateNotNullOrEmpty()]
    [string]$ProjectRoot = (Split-Path -Parent $PSScriptRoot),

    [ValidateSet('amd64', 'arm64')]
    [string]$Architecture = 'amd64',

    [ValidateNotNullOrEmpty()]
    [string]$Version = '0.1.0',

    [switch]$Installer,

    [string]$InnoSetupExe = ''
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$previousOutputEncoding = [Console]::OutputEncoding
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$buildDirectory = $null
try {
    $goCommand = Get-Command -Name $GoExe -CommandType Application | Select-Object -First 1
    $projectPath = (Resolve-Path -LiteralPath $ProjectRoot).ProviderPath
    if (-not (Test-Path -LiteralPath (Join-Path $projectPath 'go.mod') -PathType Leaf)) {
        throw "Go module file is missing from '$projectPath'."
    }

    $packageScripts = foreach ($name in 'install.ps1', 'uninstall.ps1') {
        $scriptPath = Join-Path $PSScriptRoot $name
        if (-not (Test-Path -LiteralPath $scriptPath -PathType Leaf)) {
            throw "Required package script is missing: '$scriptPath'."
        }
        $scriptPath
    }

    $outputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDirectory)
    $targetArch = $Architecture.ToLowerInvariant()
    $normalizedVersion = $Version.TrimStart('v', 'V')
    $archiveName = "EnvDock-v$normalizedVersion-windows-$targetArch.zip"
    $archivePath = Join-Path $outputPath $archiveName
    $buildDirectory = Join-Path $outputPath ".envdock-build-$([guid]::NewGuid())"
    $packageDirectory = Join-Path $buildDirectory 'package'
    $null = [IO.Directory]::CreateDirectory($packageDirectory)
    $exePath = Join-Path $packageDirectory 'EnvDock.exe'

    Push-Location -LiteralPath $projectPath
    $previousGoOS = $env:GOOS
    $previousGoArch = $env:GOARCH
    $previousCgo = $env:CGO_ENABLED
    $previousGoWork = $env:GOWORK
    try {
        $env:GOOS = 'windows'
        $env:GOARCH = $targetArch
        $env:CGO_ENABLED = '0'
        $env:GOWORK = 'off'
        $gitCommit = ''
        try {
            $rev = (& git -C $projectPath rev-parse --short HEAD 2>$null)
            if ($LASTEXITCODE -eq 0 -and $rev) {
                $gitCommit = "$rev".Trim()
            }
        } catch {}
        $buildTime = [DateTimeOffset]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
        $ldflags = "-H=windowsgui -s -w -X envdock/internal/workbench.AppVersion=$normalizedVersion -X envdock/internal/workbench.GitCommit=$gitCommit -X envdock/internal/workbench.BuildTime=$buildTime"
        & $goCommand.Source build -mod=readonly -buildvcs=false -ldflags $ldflags -o $exePath .
        if ($LASTEXITCODE -ne 0) {
            throw "Go build failed with exit code $LASTEXITCODE."
        }
    } finally {
        $env:GOOS = $previousGoOS
        $env:GOARCH = $previousGoArch
        $env:CGO_ENABLED = $previousCgo
        $env:GOWORK = $previousGoWork
        Pop-Location
    }

    Copy-Item -LiteralPath $packageScripts -Destination $packageDirectory
    $temporaryArchive = Join-Path $buildDirectory $archiveName
    [IO.Compression.ZipFile]::CreateFromDirectory($packageDirectory, $temporaryArchive)
    [IO.File]::Move($temporaryArchive, $archivePath, $true)
    Write-Output $archivePath

    if ($Installer) {
        $issPath = Join-Path $PSScriptRoot 'envdock.iss'
        if (-not (Test-Path -LiteralPath $issPath -PathType Leaf)) {
            throw "Inno Setup script is missing: '$issPath'."
        }

        $isccPath = $InnoSetupExe
        if (-not $isccPath) {
            $isccCmd = Get-Command -Name 'ISCC.exe' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
            if ($isccCmd) {
                $isccPath = $isccCmd.Source
            } else {
                $candidates = @(
                    (Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe'),
                    'C:\Program Files (x86)\Inno Setup 6\ISCC.exe',
                    'C:\Program Files\Inno Setup 6\ISCC.exe'
                )
                $isccPath = $candidates | Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } | Select-Object -First 1
            }
        }
        if (-not $isccPath -or -not (Test-Path -LiteralPath $isccPath -PathType Leaf)) {
            throw "Inno Setup compiler (ISCC.exe) was not found. Install Inno Setup 6 or pass -InnoSetupExe."
        }

        $setupBaseName = "EnvDock-v$normalizedVersion-windows-$targetArch-setup"
        $setupPath = Join-Path $outputPath "$setupBaseName.exe"
        & $isccPath /Q "/DAppVersion=$normalizedVersion" "/DAppArch=$targetArch" "/DSourceDir=$packageDirectory" "/DOutputDir=$outputPath" "/DOutputBaseFilename=$setupBaseName" $issPath
        if ($LASTEXITCODE -ne 0) {
            throw "Inno Setup compilation failed with exit code $LASTEXITCODE."
        }
        Write-Output $setupPath
    }
} finally {
    try {
        if ($buildDirectory -and [IO.Directory]::Exists($buildDirectory)) {
            [IO.Directory]::Delete($buildDirectory, $true)
        }
    } finally {
        [Console]::OutputEncoding = $previousOutputEncoding
    }
}
