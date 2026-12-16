Option Explicit
Dim shell, fso, folder, launcher
Set shell = CreateObject("WScript.Shell")
Set fso = CreateObject("Scripting.FileSystemObject")
folder = fso.GetParentFolderName(WScript.ScriptFullName)
launcher = fso.BuildPath(folder, "INICIAR-MARKYS-PDV.bat")
shell.Run """" & launcher & """", 0, False
