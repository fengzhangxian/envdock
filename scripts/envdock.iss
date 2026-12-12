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
  #define OutputBaseFilename "EnvDock-v" + AppVersion + "-windows-" + AppArch + "-setup"
#endif

[Setup]
AppId={{B7D9E4A1-6C3F-4B2A-9F1E-8A5D2C7E3B10}
AppName=EnvDock
AppVersion={#AppVersion}
AppVerName=EnvDock {#AppVersion}
VersionInfoVersion={#AppVersion}.0
VersionInfoProductVersion={#AppVersion}.0
AppPublisher=EnvDock
AppPublisherURL=https://github.com/fengzhangxian/envdock
AppSupportURL=https://github.com/fengzhangxian/envdock/issues
DefaultDirName={localappdata}\Programs\EnvDock
DefaultGroupName=EnvDock
DisableProgramGroupPage=yes
PrivilegesRequired=admin
UsedUserAreasWarning=no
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
CloseApplications=no
RestartApplications=no
RestartIfNeededByRun=no
AlwaysRestart=no

[Languages]
Name: "chinesesimplified"; MessagesFile: "compiler:Default.isl,ChineseSimplified.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"

[Files]
Source: "{#SourceDir}\EnvDock.exe"; DestDir: "{app}"; Flags: ignoreversion; BeforeInstall: PrepareEnvDockReplace

[Icons]
Name: "{userprograms}\EnvDock"; Filename: "{app}\EnvDock.exe"; WorkingDir: "{app}"; IconFilename: "{app}\EnvDock.exe"
Name: "{userdesktop}\EnvDock"; Filename: "{app}\EnvDock.exe"; WorkingDir: "{app}"; IconFilename: "{app}\EnvDock.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\EnvDock.exe"; Description: "{cm:LaunchProgram,EnvDock}"; Flags: nowait postinstall skipifsilent
Filename: "{app}\EnvDock.exe"; Flags: nowait skipifnotsilent; Check: ShouldRelaunchAfterSilentUpdate

[UninstallRun]
Filename: "schtasks.exe"; Parameters: "/Delete /TN ""EnvDock"" /F"; Flags: runhidden; RunOnceId: "DeleteEnvDockLogonTask"

[Code]
function ShouldRelaunchAfterSilentUpdate: Boolean;
var
  I: Integer;
begin
  Result := False;
  for I := 1 to ParamCount do
  begin
    if CompareText(ParamStr(I), '/ENVDOCK_RELAUNCH') = 0 then
    begin
      Result := True;
      Exit;
    end;
  end;
end;

procedure CleanupOldBackups(const Dir: String);
var
  FindRec: TFindRec;
begin
  if FindFirst(Dir + '\EnvDock.exe.old*', FindRec) then
  begin
    try
      repeat
        if (FindRec.Attributes and FILE_ATTRIBUTE_DIRECTORY) = 0 then
          DeleteFile(Dir + '\' + FindRec.Name);
      until not FindNext(FindRec);
    finally
      FindClose(FindRec);
    end;
  end;
end;

procedure StopRunningEnvDock;
var
  ResultCode: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/F /IM EnvDock.exe', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  Sleep(400);
end;

procedure PrepareEnvDockReplace;
var
  AppDir, ExePath, BackupPath: String;
begin
  AppDir := ExpandConstant('{app}');
  ExePath := AppDir + '\EnvDock.exe';
  CleanupOldBackups(AppDir);
  StopRunningEnvDock;
  if FileExists(ExePath) then
  begin
    if not DeleteFile(ExePath) then
    begin
      // If a background MCP proxy immediately respawned and locked EnvDock.exe,
      // rename the old binary aside in-place so overwrite succeeds without reboot.
      BackupPath := ExePath + '.old.' + GetDateTimeString('yyyymmddhhnnss', '', '');
      RenameFile(ExePath, BackupPath);
    end;
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    // Remove legacy non-elevated HKCU uninstall entry so Windows only lists one EnvDock entry.
    RegDeleteKeyIncludingSubkeys(HKCU, 'Software\Microsoft\Windows\CurrentVersion\Uninstall\{B7D9E4A1-6C3F-4B2A-9F1E-8A5D2C7E3B10}_is1');
    CleanupOldBackups(ExpandConstant('{app}'));
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    StopRunningEnvDock;
    CleanupOldBackups(ExpandConstant('{app}'));
  end;
end;
