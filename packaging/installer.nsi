; Build via packaging/installer.py, which verifies the ZIP and creates payload.nsh.
Target amd64-unicode
RequestExecutionLevel user
SetCompressor /FINAL zlib
CRCCheck force
!include MUI2.nsh
!include payload.nsh

!define PRODUCT "原映 QPlay"
!define APPDIR "$LOCALAPPDATA\Programs\QPlay"
!define APPKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\QPlay.OriginalPlayer"
Name "${PRODUCT} ${VERSION}"
OutFile "QPlay-${VERSION}-setup-x64.exe"
InstallDir "${APPDIR}"
BrandingText "${PRODUCT} ${VERSION}  ·  Windows x64"
VIProductVersion "${VERSION}.0"
VIAddVersionKey /LANG=2052 "ProductName" "${PRODUCT}"
VIAddVersionKey /LANG=2052 "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "FileDescription" "${PRODUCT} 安装程序"
VIAddVersionKey /LANG=2052 "LegalCopyright" "QPlay contributors"

!define MUI_ICON "mark.ico"
!define MUI_UNICON "mark.ico"
!define MUI_WELCOMEPAGE_TITLE "安装 ${PRODUCT} ${VERSION}"
!define MUI_WELCOMEPAGE_TEXT "原映将为当前用户安装到以下目录。$\r$\n$\r$\n$INSTDIR$\r$\n$\r$\n你可以从桌面或开始菜单打开原映。$\r$\n$\r$\n点击「下一步」开始安装。"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!define MUI_UNCONFIRMPAGE_TEXT_TOP "卸载将保留下载文件、播放进度和本机登录状态。若要清除登录信息，请先取消卸载，打开原映，点击右上角的账号按钮，选择「退出登录」，再通过电源按钮退出程序。"
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_UNPAGE_FINISH
!insertmacro MUI_LANGUAGE "SimpChinese"

; Match tray_instance_windows.go exactly. Hold the same auto-reset event
; during file operations so no second installer or app starts mid-update.
!macro InstanceGuard Prefix
Function ${Prefix}Guard
  System::Call 'advapi32::OpenProcessToken(p -1, i 8, *p .r0) i .r1'
  StrCmp $1 0 failed
  ; TOKEN_USER with SECURITY_MAX_SID_SIZE fits in 128 bytes on x64.
  System::Alloc 128
  Pop $2
  System::Call 'advapi32::GetTokenInformation(p r0, i 1, p r2, i 128, *i .r3) i .r1'
  System::Call 'kernel32::CloseHandle(p r0)'
  StrCmp $1 0 freeFailed
  System::Call '*$2(p .r3)'
  System::Call 'advapi32::ConvertSidToStringSidW(p r3, *p .r4) i .r1'
  StrCmp $1 0 freeFailed
  System::Free $2
  System::Call 'kernel32::lstrcpynW(w .r5, p r4, i ${NSIS_MAX_STRLEN})'
  System::Call 'kernel32::LocalFree(p r4)'
  StrCmp $5 "" failed
  retry:
    System::Call 'kernel32::CreateEventW(p 0, i 0, i 0, w "Local\QPlay.Desktop.v2.$5") p .r1 ?e'
    Pop $0
    StrCmp $1 0 failed
    StrCmp $0 183 busy
    ; On success this handle is intentionally kept until process exit.
    Return
  busy:
    System::Call 'kernel32::CloseHandle(p r1)'
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "原映正在运行。请点击原映主窗口的电源按钮，或右键点击托盘图标并选择「退出原映」。如有其他原映安装窗口，请先关闭，再点击「重试」。" /SD IDCANCEL IDRETRY retry
    SetErrorLevel 32
    Quit
  freeFailed:
    System::Free $2
  failed:
    MessageBox MB_OK|MB_ICONSTOP "无法确认当前用户的原映是否正在运行，已停止操作。" /SD IDOK
    SetErrorLevel 1
    Quit
FunctionEnd
!macroend
!insertmacro InstanceGuard ""
!insertmacro InstanceGuard "un."

; Reject junctions in the installation tree before writing or deleting files.
!macro CheckDir Relative
  System::Call 'kernel32::GetFileAttributesW(w "$INSTDIR\${Relative}") i .r0'
  ${If} $0 != -1
    IntOp $0 $0 & 0x410
    StrCmp $0 16 +2
    Goto conflict
  ${EndIf}
!macroend

!macro CheckFile Relative
  System::Call 'kernel32::GetFileAttributesW(w "$INSTDIR\${Relative}") i .r0'
  ${If} $0 != -1
    StrCmp $9 "" conflict
    IntOp $0 $0 & 0x410
    StrCmp $0 0 +2
    Goto conflict
  ${EndIf}
!macroend

!macro CheckPaths
  !insertmacro CheckDir "."
  !insertmacro PayloadDirs CheckDir
  !insertmacro PayloadFiles CheckFile
  !insertmacro CheckFile "Uninstall.exe"
  Return
  conflict:
    MessageBox MB_OK|MB_ICONSTOP "安装目录中存在同名文件或目录链接。为保护现有数据，已停止操作。$\r$\n$INSTDIR" /SD IDOK
    SetErrorLevel 1
    Quit
!macroend

Function .onInit
  SetShellVarContext current
  SetRegView 64
  StrCpy $INSTDIR "${APPDIR}"
  Call Guard
  ReadRegStr $9 HKCU "${APPKEY}" "InstallLocation"
  StrCmp $9 "" check
  StrCmp $9 "$INSTDIR" 0 conflict
  IfFileExists "$INSTDIR\Uninstall.exe" check conflict
  check:
  !insertmacro CheckPaths
FunctionEnd

Function un.onInit
  SetShellVarContext current
  SetRegView 64
  ReadRegStr $9 HKCU "${APPKEY}" "InstallLocation"
  StrCmp $9 "${APPDIR}" 0 conflict
  StrCmp $INSTDIR $9 0 conflict
  Call un.Guard
  !insertmacro CheckPaths
FunctionEnd

; Preserve existing shortcuts, including user replacements.
!macro Shortcut Folder Key
  ${IfNot} ${FileExists} "${Folder}\${PRODUCT}.lnk"
    CreateShortcut "${Folder}\${PRODUCT}.lnk" "$INSTDIR\QPlay.exe" "" "$INSTDIR\QPlay.exe" 0
    GetFileTime "${Folder}\${PRODUCT}.lnk" $0 $1
    WriteRegStr HKCU "${APPKEY}" "${Key}" "$0-$1"
  ${EndIf}
!macroend

!macro RemoveShortcut Folder Key
  ReadRegStr $2 HKCU "${APPKEY}" "${Key}"
  ${If} $2 != ""
    GetFileTime "${Folder}\${PRODUCT}.lnk" $0 $1
    ${If} $2 == "$0-$1"
      Delete "${Folder}\${PRODUCT}.lnk"
    ${EndIf}
  ${EndIf}
!macroend

Section "安装"
  SetOutPath "$INSTDIR"
  File /r "QPlay\*"
  SetOutPath "$INSTDIR"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "${APPKEY}" "DisplayName" "${PRODUCT}"
  WriteRegStr HKCU "${APPKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${APPKEY}" "Publisher" "QPlay"
  WriteRegStr HKCU "${APPKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${APPKEY}" "DisplayIcon" "$INSTDIR\QPlay.exe,0"
  WriteRegStr HKCU "${APPKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${APPKEY}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${APPKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${APPKEY}" "NoRepair" 1
  WriteRegDWORD HKCU "${APPKEY}" "EstimatedSize" ${SIZE_KB}
  !insertmacro Shortcut "$DESKTOP" DesktopStamp
  !insertmacro Shortcut "$SMPROGRAMS" StartMenuStamp
SectionEnd

!macro RemoveFile Relative
  Delete "$INSTDIR\${Relative}"
!macroend
!macro RemoveDir Relative
  RMDir "$INSTDIR\${Relative}"
!macroend
Section "Uninstall"
  SetOutPath "$TEMP"
  ClearErrors
  !insertmacro PayloadFiles RemoveFile
  IfErrors removalFailed
  !insertmacro RemoveShortcut "$DESKTOP" DesktopStamp
  !insertmacro RemoveShortcut "$SMPROGRAMS" StartMenuStamp
  Delete "$INSTDIR\Uninstall.exe"
  DeleteRegKey HKCU "${APPKEY}"
  !insertmacro PayloadDirs RemoveDir
  RMDir "$INSTDIR"
  Goto done
  removalFailed:
    MessageBox MB_OK|MB_ICONSTOP "无法删除部分程序文件。请关闭原映和播放窗口后重试。" /SD IDOK
    SetErrorLevel 1
    Abort
  done:
SectionEnd
