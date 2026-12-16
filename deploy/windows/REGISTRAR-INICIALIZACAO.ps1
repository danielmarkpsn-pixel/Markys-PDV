#requires -Version 5.1
$ErrorActionPreference = "Stop"
$startupFolder = [Environment]::GetFolderPath("Startup")
$shortcutPath = Join-Path $startupFolder "MARKYS PDV Servidor.lnk"
$launcherPath = Join-Path $PSScriptRoot "INICIAR-MARKYS-PDV.vbs"
if (-not (Test-Path $launcherPath)) { throw "Inicializador do MARKYS PDV nao foi encontrado." }
$shell = New-Object -ComObject WScript.Shell
$link = $shell.CreateShortcut($shortcutPath)
$link.TargetPath = Join-Path $env:SystemRoot "System32\wscript.exe"
$link.Arguments = '"' + $launcherPath + '"'
$link.WorkingDirectory = $PSScriptRoot
$link.Description = "Iniciar servidor MARKYS PDV"
$link.Save()
Write-Host "Inicializacao automatica configurada para o usuario atual do Windows."
