#define MyAppName "MARKYS PDV"
#define MyAppVersion "1.0.0"
#define MyAppPublisher "MARKYS"
#define MyAppExeName "MARKYS-PDV.exe"

[Setup]
AppId={{7A1A7B89-0A45-4B7A-9A8B-7B7D3C4E5F61}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={localappdata}\Programs\MARKYS PDV
DefaultGroupName=MARKYS PDV
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64
ArchitecturesInstallIn64BitMode=x64
OutputDir=..\..\dist\release
OutputBaseFilename=MARKYS-PDV-Setup
SetupIconFile=..\..\dist\MARKYS-PDV.ico
UninstallDisplayIcon={app}\{#MyAppExeName}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
CloseApplications=yes
RestartApplications=no
Uninstallable=yes

[Dirs]
Name: "{app}\data"; Flags: uninsneveruninstall

[Files]
Source: "..\..\dist\installer\MARKYS-PDV.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\MicrosoftEdgeWebView2Setup.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INICIAR-MARKYS-PDV.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INICIAR-MARKYS-PDV.vbs"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INSTALAR-WEBVIEW2.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\CONFIGURAR-SERVIDOR-LAN.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\REGISTRAR-INICIALIZACAO.ps1"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{autodesktop}\MARKYS PDV"; Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; IconFilename: "{app}\MARKYS-PDV.exe"
Name: "{autoprograms}\MARKYS PDV\MARKYS PDV"; Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; IconFilename: "{app}\MARKYS-PDV.exe"
Name: "{autoprograms}\MARKYS PDV\Desinstalar MARKYS PDV"; Filename: "{uninstallexe}"

[Run]
Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; Description: "Abrir MARKYS PDV"; Flags: postinstall nowait skipifsilent
