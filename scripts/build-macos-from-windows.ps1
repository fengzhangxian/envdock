#Requires -Version 7.0
[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidateNotNullOrEmpty()]
    [string]$OutputDirectory,

    [ValidateNotNullOrEmpty()]
    [string]$GoExe = 'go.exe',

    [ValidateNotNullOrEmpty()]
    [string]$PythonExe = 'python',

    [ValidateNotNullOrEmpty()]
    [string]$ProjectRoot = (Split-Path -Parent $PSScriptRoot),

    [ValidateSet('arm64', 'amd64')]
    [string]$Architecture = 'arm64',

    [ValidateNotNullOrEmpty()]
    [string]$Version = '0.5.0'
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$previousOutputEncoding = [Console]::OutputEncoding
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$buildDirectory = $null
try {
    $goCommand = Get-Command -Name $GoExe -CommandType Application | Select-Object -First 1
    $pyCommand = Get-Command -Name $PythonExe -CommandType Application | Select-Object -First 1
    $projectPath = (Resolve-Path -LiteralPath $ProjectRoot).ProviderPath
    if (-not (Test-Path -LiteralPath (Join-Path $projectPath 'go.mod') -PathType Leaf)) {
        throw "Go module file is missing from '$projectPath'."
    }

    $helperScript = Join-Path $PSScriptRoot 'macos-icns.py'
    $icoPath = Join-Path $projectPath 'internal\desktop\envdock.ico'
    if (-not (Test-Path -LiteralPath $helperScript -PathType Leaf)) {
        throw "Required helper script is missing: '$helperScript'."
    }

    $outputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDirectory)
    $null = [IO.Directory]::CreateDirectory($outputPath)
    $targetArch = $Architecture.ToLowerInvariant()
    $normalizedVersion = $Version.TrimStart('v', 'V')
    $archiveName = "EnvDock-v$normalizedVersion-darwin-$targetArch.zip"
    $archivePath = Join-Path $outputPath $archiveName
    $buildDirectory = Join-Path $outputPath ".envdock-macos-build-$([guid]::NewGuid())"
    $appDirectory = Join-Path $buildDirectory 'EnvDock.app'
    $macOSDir = Join-Path $appDirectory 'Contents\MacOS'
    $resourcesDir = Join-Path $appDirectory 'Contents\Resources'
    $null = [IO.Directory]::CreateDirectory($macOSDir)
    $null = [IO.Directory]::CreateDirectory($resourcesDir)
    $binPath = Join-Path $macOSDir 'EnvDock'

    Push-Location -LiteralPath $projectPath
    $previousGoOS = $env:GOOS
    $previousGoArch = $env:GOARCH
    $previousCgo = $env:CGO_ENABLED
    $previousGoWork = $env:GOWORK
    try {
        $env:GOOS = 'darwin'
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
        $ldflags = "-s -w -X envdock/internal/workbench.AppVersion=$normalizedVersion -X envdock/internal/workbench.GitCommit=$gitCommit -X envdock/internal/workbench.BuildTime=$buildTime"
        & $goCommand.Source build -mod=readonly -buildvcs=false -ldflags $ldflags -o $binPath .
        if ($LASTEXITCODE -ne 0) {
            throw "Go darwin/$targetArch build failed with exit code $LASTEXITCODE."
        }
    } finally {
        $env:GOOS = $previousGoOS
        $env:GOARCH = $previousGoArch
        $env:CGO_ENABLED = $previousCgo
        $env:GOWORK = $previousGoWork
        Pop-Location
    }

    $icnsPath = Join-Path $resourcesDir 'EnvDock.icns'
    & $pyCommand.Source -X utf8 $helperScript icns $icoPath $icnsPath
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to generate EnvDock.icns (exit code $LASTEXITCODE)."
    }

    $plist = @"
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleDisplayName</key>
  <string>EnvDock</string>
  <key>CFBundleExecutable</key>
  <string>EnvDock</string>
  <key>CFBundleIconFile</key>
  <string>EnvDock</string>
  <key>CFBundleIdentifier</key>
  <string>com.envdock.app</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>EnvDock</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>$normalizedVersion</string>
  <key>CFBundleVersion</key>
  <string>$normalizedVersion</string>
  <key>LSApplicationCategoryType</key>
  <string>public.app-category.developer-tools</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>NSPrincipalClass</key>
  <string>NSApplication</string>
  <key>NSSupportsAutomaticGraphicsSwitching</key>
  <true/>
</dict>
</plist>
"@
    $plistPath = Join-Path $appDirectory 'Contents\Info.plist'
    [IO.File]::WriteAllText($plistPath, ($plist -replace "`r`n", "`n"), [Text.UTF8Encoding]::new($false))

    $tempZip = Join-Path $buildDirectory $archiveName
    & $pyCommand.Source -X utf8 $helperScript zip $appDirectory $tempZip
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to package macOS app zip (exit code $LASTEXITCODE)."
    }
    [IO.File]::Move($tempZip, $archivePath, $true)
    Write-Output $archivePath
} finally {
    try {
        if ($buildDirectory -and [IO.Directory]::Exists($buildDirectory)) {
            [IO.Directory]::Delete($buildDirectory, $true)
        }
    } finally {
        [Console]::OutputEncoding = $previousOutputEncoding
    }
}
