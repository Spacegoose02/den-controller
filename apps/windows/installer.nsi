; The Windows installer. It installs for one person and needs no administrator.
; apps/build.sh passes VERSION, EXE, ICON and OUTFILE.
Unicode true
!include MUI2.nsh
!define NAME "Den Controller"
!define KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\DenController"

Name "${NAME}"
OutFile "${OUTFILE}"
InstallDir "$LOCALAPPDATA\Programs\Den Controller"
RequestExecutionLevel user
SetCompressor /SOLID lzma
ManifestDPIAware true

VIProductVersion "${VERSION}.0"
VIAddVersionKey ProductName "${NAME}"
VIAddVersionKey FileDescription "${NAME} setup"
VIAddVersionKey FileVersion "${VERSION}"
VIAddVersionKey ProductVersion "${VERSION}"
VIAddVersionKey LegalCopyright ""

!define MUI_ICON "${ICON}"
!define MUI_UNICON "${ICON}"
!define MUI_COMPONENTSPAGE_NODESC
!define MUI_FINISHPAGE_RUN "$INSTDIR\Den Controller.exe"
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE English

Section "${NAME}"
  SectionIn RO
  SetOutPath $INSTDIR
  File "/oname=Den Controller.exe" "${EXE}"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateDirectory "$SMPROGRAMS\Den Controller"
  CreateShortcut "$SMPROGRAMS\Den Controller\Den Controller.lnk" "$INSTDIR\Den Controller.exe"
  CreateShortcut "$SMPROGRAMS\Den Controller\Change the controller's address.lnk" "$INSTDIR\Den Controller.exe" "-setup"
  WriteRegStr HKCU "${KEY}" DisplayName "${NAME}"
  WriteRegStr HKCU "${KEY}" DisplayVersion "${VERSION}"
  WriteRegStr HKCU "${KEY}" DisplayIcon "$INSTDIR\Den Controller.exe"
  WriteRegStr HKCU "${KEY}" Publisher "Den Controller"
  WriteRegStr HKCU "${KEY}" URLInfoAbout "https://github.com/Spacegoose02/den-controller"
  WriteRegStr HKCU "${KEY}" UninstallString '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${KEY}" QuietUninstallString '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${KEY}" NoModify 1
  WriteRegDWORD HKCU "${KEY}" NoRepair 1
  SectionGetSize 0 $0
  WriteRegDWORD HKCU "${KEY}" EstimatedSize $0
SectionEnd

Section "Shortcut on the desktop"
  CreateShortcut "$DESKTOP\Den Controller.lnk" "$INSTDIR\Den Controller.exe"
SectionEnd

Section Uninstall
  Delete "$INSTDIR\Den Controller.exe"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Den Controller\Den Controller.lnk"
  Delete "$SMPROGRAMS\Den Controller\Change the controller's address.lnk"
  RMDir "$SMPROGRAMS\Den Controller"
  Delete "$DESKTOP\Den Controller.lnk"
  Delete "$APPDATA\den-controller\app.json"
  RMDir "$APPDATA\den-controller"
  DeleteRegKey HKCU "${KEY}"
SectionEnd
