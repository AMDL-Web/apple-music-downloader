; Custom NSIS hooks for AMDL Desktop.
; Removes "$INSTDIR\bin" from the current user's PATH when the app is
; uninstalled. Delegating to AMDL.exe avoids NSIS's 1024-byte string limit on
; long PATH values while reusing the exact registry and WM_SETTINGCHANGE logic.
!macro customUnInstall
  IfFileExists "$INSTDIR\AMDL.exe" 0 +2
    ExecWait '"$INSTDIR\AMDL.exe" --uninstall-cli'
!macroend
