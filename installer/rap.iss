; RAP installer (Inno Setup 6.7). Per user, no administrator rights. Normally run by build.ps1:
;   ISCC /DMyAppVersion=3.0.0 installer\rap.iss

#ifndef MyAppVersion
  #error Pass the version with /DMyAppVersion=x.y.z
#endif
#ifndef MyAppNumericVersion
  #define MyAppNumericVersion "0.0.0.0"
#endif
#ifndef AppExe
  #define AppExe "..\dist\rap.exe"
#endif
; overridden only to test removal without touching real settings
#ifndef SettingsDir
  #define SettingsDir "{localappdata}\RAP"
#endif
#define AppMutexName "RAP-7f1f6a52"

[Setup]
AppId={{6C1B7E52-2B0D-4B57-9E55-7F1F6A523A10}
AppName=RAP
AppVersion={#MyAppVersion}
AppVerName=RAP {#MyAppVersion}
AppPublisher=RAP
VersionInfoVersion={#MyAppNumericVersion}
DefaultDirName={localappdata}\Programs\RAP
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0.17763
WizardStyle=modern dark
SetupIconFile=..\cmd\rap\rap.ico
UninstallDisplayIcon={app}\rap.exe
CloseApplications=yes
RestartApplications=no
Compression=lzma2
SolidCompression=yes
OutputDir=..\dist
OutputBaseFilename=RAP-Setup-{#MyAppVersion}

[Tasks]
Name: "desktopicon"; Description: "Create a desktop shortcut"; Flags: unchecked
Name: "startup"; Description: "Start RAP when I sign in to Windows"; Flags: unchecked

[Files]
Source: "{#AppExe}"; DestDir: "{app}"; DestName: "rap.exe"; Flags: ignoreversion

[Icons]
Name: "{autoprograms}\RAP"; Filename: "{app}\rap.exe"
Name: "{autodesktop}\RAP"; Filename: "{app}\rap.exe"; Tasks: desktopicon

[Registry]
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "RAP"; ValueData: """{app}\rap.exe"" -hidden"; Flags: uninsdeletevalue; Tasks: startup
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: none; ValueName: "RAP"; Flags: deletevalue; Tasks: not startup

[Run]
Filename: "{app}\rap.exe"; Description: "Open RAP"; Flags: postinstall nowait skipifsilent

[Code]
var
  RemoveSettings: Boolean;

// Asks a running RAP to exit and waits up to 10 s for its mutex to go.
function StopRAP: Boolean;
var
  Code, I: Integer;
begin
  if CheckForMutexes('{#AppMutexName}') and FileExists(ExpandConstant('{app}\rap.exe')) then
  begin
    Exec(ExpandConstant('{app}\rap.exe'), '-quit', '', SW_HIDE, ewNoWait, Code);
    for I := 1 to 50 do
    begin
      if not CheckForMutexes('{#AppMutexName}') then Break;
      Sleep(200);
    end;
  end;
  Result := not CheckForMutexes('{#AppMutexName}');
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  StopRAP; // if it stays, CloseApplications (Restart Manager) deals with the locked file
  Result := '';
end;

function InitializeUninstall: Boolean;
begin
  Result := StopRAP;
  if not Result then
    SuppressibleMsgBox('RAP is still running. Close it, then uninstall again.', mbError, MB_OK, IDOK);
end;

procedure AskAboutSettings;
var
  Form: TSetupForm;
  Box: TNewCheckBox;
  OK: TNewButton;
begin
  Form := CreateCustomForm(ScaleX(360), ScaleY(90), False, True);
  try
    Form.Caption := 'Uninstall RAP';
    Box := TNewCheckBox.Create(Form);
    Box.Parent := Form;
    Box.SetBounds(ScaleX(16), ScaleY(16), ScaleX(328), ScaleY(20));
    Box.Caption := 'Also remove my RAP settings (ID, password, sign-in)';
    OK := TNewButton.Create(Form);
    OK.Parent := Form;
    OK.SetBounds(ScaleX(260), ScaleY(52), ScaleX(84), ScaleY(26));
    OK.Caption := 'Continue';
    OK.ModalResult := mrOk;
    OK.Default := True;
    RemoveSettings := (Form.ShowModal = mrOk) and Box.Checked;
  finally
    Form.Free;
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    if ExpandConstant('{param:REMOVESETTINGS|0}') = '1' then
      RemoveSettings := True
    else if not UninstallSilent then
      AskAboutSettings;
  end;
  if (CurUninstallStep = usPostUninstall) and RemoveSettings then
    DelTree(ExpandConstant('{#SettingsDir}'), True, True, True);
end;
