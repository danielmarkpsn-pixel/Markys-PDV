#define MyAppName "MarKys PDV"
#define MyAppVersion "1.0.0"
#define MyAppPublisher "MarKys"
#define MyAppExeName "MARKYS-PDV.exe"

[Setup]
AppId={{7A1A7B89-0A45-4B7A-9A8B-7B7D3C4E5F61}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={localappdata}\Programs\MarKys PDV
DefaultGroupName=MarKys PDV
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64
ArchitecturesInstallIn64BitMode=x64
OutputDir=..\..\dist\release
OutputBaseFilename=MARKYS-PDV-Setup
SetupIconFile=..\..\dist\MARKYS-PDV.ico
UninstallDisplayIcon={app}\MarKys-PDV.ico
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
WizardImageFile=wizard-grande.bmp,wizard-grande@2x.bmp
WizardSmallImageFile=wizard-pequeno.bmp,wizard-pequeno@2x.bmp
WizardImageStretch=no
AppPublisherURL=https://pdv.markysconvites.com
AppSupportURL=https://pdv.markysconvites.com
AppCopyright=MarKys
VersionInfoCompany=MarKys
VersionInfoDescription=Instalador do MarKys PDV — o caixa da sua loja, sem mensalidade
VersionInfoProductName=MarKys PDV
CloseApplications=yes
RestartApplications=no
Uninstallable=yes

[Languages]
Name: "brazilianportuguese"; MessagesFile: "BrazilianPortuguese.isl"

[Messages]
WelcomeLabel1=Bem-vindo ao instalador do MarKys PDV
WelcomeLabel2=Este assistente vai instalar o MarKys PDV no seu computador.%n%nVocê ganha 7 dias de teste grátis, com o sistema completo. Depois, a ativação é uma compra única, sem mensalidade.%n%nDúvidas? Chame no WhatsApp (92) 98474-9921.%n%nClique em Avançar para continuar.
FinishedHeadingLabel=MarKys PDV instalado!
FinishedLabel=O MarKys PDV foi instalado no seu computador.%n%nAo abrir pela primeira vez, crie a conta de gerente da sua loja e comece os 7 dias de teste grátis.%n%nPrecisou de ajuda? WhatsApp (92) 98474-9921.
FinishedLabelNoIcons=O MarKys PDV foi instalado no seu computador.%n%nAo abrir pela primeira vez, crie a conta de gerente da sua loja e comece os 7 dias de teste grátis.%n%nPrecisou de ajuda? WhatsApp (92) 98474-9921.
ClickFinish=Clique em Concluir para sair do instalador.

[Dirs]
Name: "{app}\data"; Flags: uninsneveruninstall

[Files]
Source: "..\..\dist\installer\MARKYS-PDV.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\MarKys-PDV.ico"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\MicrosoftEdgeWebView2Setup.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INICIAR-MARKYS-PDV.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INICIAR-MARKYS-PDV.vbs"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\INSTALAR-WEBVIEW2.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\CONFIGURAR-SERVIDOR-LAN.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\installer\REGISTRAR-INICIALIZACAO.ps1"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{autodesktop}\MarKys PDV"; Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; IconFilename: "{app}\MarKys-PDV.ico"
Name: "{autoprograms}\MarKys PDV\MarKys PDV"; Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; IconFilename: "{app}\MarKys-PDV.ico"
Name: "{autoprograms}\MarKys PDV\Desinstalar MarKys PDV"; Filename: "{uninstallexe}"

[Run]
Filename: "{sys}\wscript.exe"; Parameters: """{app}\INICIAR-MARKYS-PDV.vbs"""; WorkingDir: "{app}"; Description: "Abrir o MarKys PDV agora"; Flags: postinstall nowait skipifsilent
