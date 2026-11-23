#ifndef AppVersion
  #define AppVersion "0.1.0"
#endif

#ifndef AppArch
  #define AppArch "amd64"
#endif

#ifndef SourceDir
  #define SourceDir "..\dist"
#endif

#ifndef OutputDir
  #define OutputDir "..\dist"
#endif

#ifndef OutputBaseFilename
  #define OutputBaseFilename "EnvDock-windows-" + AppArch + "-setup"
#endif

[Setup]
AppId={{B7D9E4A1-6C3F-4B2A-9F1E-8A5D2C7E3B10}
AppName=EnvDock
AppVersion={#AppVersion}
AppVerName=EnvDock {#AppVersion}
AppPublisher=EnvDock
AppPublisherURL=https://github.com/fengzhangxian/envdock
AppSupportURL=https://github.com/fengzhangxian/envdock/issues
DefaultDirName={localappdata}\Programs\EnvDock
DefaultGroupName=EnvDock
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
#if AppArch == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif
OutputDir={#OutputDir}
OutputBaseFilename={#OutputBaseFilename}
SetupIconFile=..\internal\desktop\envdock.ico
UninstallDisplayIcon={app}\EnvDock.exe
UninstallDisplayName=EnvDock
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"

[Files]
Source: "{#SourceDir}\EnvDock.exe"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{userprograms}\EnvDock"; Filename: "{app}\EnvDock.exe"; WorkingDir: "{app}"; IconFilename: "{app}\EnvDock.exe"
Name: "{userdesktop}\EnvDock"; Filename: "{app}\EnvDock.exe"; WorkingDir: "{app}"; IconFilename: "{app}\EnvDock.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\EnvDock.exe"; Description: "{cm:LaunchProgram,EnvDock}"; Flags: nowait postinstall skipifsilent shellexec

[UninstallRun]
Filename: "schtasks.exe"; Parameters: "/Delete /TN ""EnvDock"" /F"; Flags: runhidden; RunOnceId: "DeleteEnvDockLogonTask"
