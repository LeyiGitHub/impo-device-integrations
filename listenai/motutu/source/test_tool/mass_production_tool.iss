#define AppName "LifelikeCore 量产工具"
#define AppVersion "1.2.7"
#define AppPublisher "LifelikeCore"
#define AppExeName "LifelikeCoreMassTool.exe"
#ifndef DistDir
  #define DistDir "..\dist\LifelikeCoreMassTool"
#endif

[Setup]
AppId={{A7C95D45-7A51-4E39-A230-E3DA266F7D67}
AppName={#AppName}
AppVersion={#AppVersion}
AppPublisher={#AppPublisher}
DefaultDirName={autopf}\LifelikeCoreMassTool
DefaultGroupName={#AppName}
OutputDir=..\dist
OutputBaseFilename=LifelikeCoreMassTool-Setup
Compression=lzma
SolidCompression=yes
WizardStyle=modern
ArchitecturesInstallIn64BitMode=x64
ArchitecturesAllowed=x64
MinVersion=10.0

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "创建桌面快捷方式"; GroupDescription: "附加任务："; Flags: unchecked

[Files]
Source: "{#DistDir}\LifelikeCoreMassTool.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#DistDir}\_internal\*"; DestDir: "{app}\_internal"; Flags: ignoreversion recursesubdirs createallsubdirs; Excludes: "*.xlsx,*.sqlite3*,*.log"

[Icons]
Name: "{group}\{#AppName}"; Filename: "{app}\{#AppExeName}"
Name: "{autodesktop}\{#AppName}"; Filename: "{app}\{#AppExeName}"; Tasks: desktopicon

[Run]
Filename: "{app}\{#AppExeName}"; Description: "启动 {#AppName}"; Flags: nowait postinstall skipifsilent
