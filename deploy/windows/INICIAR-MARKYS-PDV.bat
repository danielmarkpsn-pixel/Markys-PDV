@echo off
setlocal
cd /d "%~dp0"

if not exist "MARKYS-PDV.exe" (
  echo ERRO: MARKYS-PDV.exe nao foi encontrado.
  echo Tente reparar a instalacao do MARKYS PDV.
  pause
  exit /b 1
)

if not exist "INSTALAR-WEBVIEW2.ps1" (
  echo ERRO: componente de inicializacao WebView2 nao foi encontrado.
  pause
  exit /b 1
)

echo.
echo ============================================
echo             MARKYS PDV
echo ============================================
echo.
echo Verificando o componente Microsoft WebView2...
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0INSTALAR-WEBVIEW2.ps1"
if errorlevel 1 (
  echo.
  echo Nao foi possivel preparar o WebView2.
  echo Conecte este computador a internet e tente novamente.
  pause
  exit /b 1
)

if not exist "data" mkdir "data"
set "PDV_DB=%~dp0data\markys-pdv.db"
set "PDV_ADDR=0.0.0.0:2222"

echo.
echo Preparando acesso pela rede local...
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0CONFIGURAR-SERVIDOR-LAN.ps1"
if errorlevel 1 (
  echo AVISO: nao foi possivel concluir a configuracao do Firewall.
  echo O acesso por outros computadores pode exigir autorizacao do Windows.
)

powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0REGISTRAR-INICIALIZACAO.ps1"

start "" "%~dp0MARKYS-PDV.exe"
if errorlevel 1 (
  echo.
  echo Nao foi possivel iniciar o MARKYS PDV.
  pause
)
endlocal
