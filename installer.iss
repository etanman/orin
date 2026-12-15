; =============================================================================
; Orin — Inno Setup 安装定义（Windows 自包含版）
; -----------------------------------------------------------------------------
; 产物：orin.exe + plugins\*.dll 一并安装，用户无需单独放置 FFmpeg/LAME dll。
; 程序运行时从 exe 同目录的 plugins\ 动态库目录加载，与 Linux deb 行为一致。
;
; 编译（有一键脚本）：build-installer.ps1
;   单独手动：ISCC.exe installer.iss
; =============================================================================

; 版本号唯一来源是根目录 VERSION 文件，正常由 build-installer.ps1 读取后
; 通过 ISCC /dMyAppVersion=... 传入。下面的值仅是手动运行 ISCC 时的兜底。
#ifndef MyAppVersion
  #define MyAppVersion "1.8.1"
#endif
#ifndef MyAppName
  #define MyAppName "Orin"
#endif

#define MyAppExe "orin.exe"
#define MyAppPublisher "Orin"
#define MyAppURL ""

[Setup]
AppId={{4E6C6E0E-1D24-4A7B-9C6F-3A48E5B2C1A0}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={autopf}\{#MyAppName}
DefaultGroupName={#MyAppName}
DisableProgramGroupPage=yes
; exe 与 plugins 必须在同一目录，故用 64 位/32 位统一安装，不区分 bitness
ArchitecturesInstallIn64BitMode=x64compatible
; 安装模式由用户在向导中选择：所有用户（管理员，装 Program Files）/ 仅当前用户（免 UAC，装 localappdata\Programs）
PrivilegesRequired=admin
PrivilegesRequiredOverridesAllowed=dialog commandline
; 目录页设为 auto：per-user 模式自动落到 {localappdata}\Programs，per-machine 模式用 {autopf}
DisableDirPage=auto
OutputDir=dist
OutputBaseFilename=orin_{#MyAppVersion}_windows_x64
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
; 卸载时移除整个安装目录（含 plugins dll）
UninstallDisplayName={#MyAppName}
CloseApplications=yes

[Languages]
Name: "chinesesimp"; MessagesFile: "compiler:Languages\ChineseSimplified.isl"
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked

[Files]
; 主程序 + 全部插件 dll（自包含，必须同目录）
Source: "orin.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "plugins\*.dll"; DestDir: "{app}\plugins"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{group}\{#MyAppName}"; Filename: "{app}\{#MyAppExe}"
Name: "{group}\卸载 {#MyAppName}"; Filename: "{uninstallexe}"
Name: "{autodesktop}\{#MyAppName}"; Filename: "{app}\{#MyAppExe}"; Tasks: desktopicon

[Run]
Filename: "{app}\{#MyAppExe}"; Description: "{cm:LaunchProgram,{#MyAppName}}"; Flags: nowait postinstall skipifsilent

[UninstallDelete]
; 确保 plugins、配置残留一并清理（某些 dll 可能被占用，best effort）
Type: filesandordirs; Name: "{app}\plugins"
Type: dirifempty; Name: "{app}"
