@echo off
setlocal
cd /d "%~dp0"

if not exist "MARKYS-PDV-windows-amd64.exe" (
  echo ERRO: MARKYS-PDV-windows-amd64.exe nao foi encontrado.
  echo Extraia todos os arquivos do pacote para uma pasta antes de iniciar.
  pause
  exit /b 1
)

if not exist "INSTALAR-WEBVIEW2.ps1" (
  echo ERRO: instalador do WebView2 nao foi encontrado no pacote.
  pause
  exit /b 1
)

echo.
echo ============================================
echo          MARKYS PDV - DESKTOP
echo ============================================
echo.
echo Verificando o componente Microsoft WebView2...
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0INSTALAR-WEBVIEW2.ps1"
if errorlevel 1 (
  echo.
  echo Nao foi possivel preparar o WebView2.
  echo Se for a primeira instalacao, conecte este computador a internet e tente novamente.
  pause
  exit /b 1
)

if not exist "data" mkdir "data"
set "PDV_DB=%~dp0data\markys-pdv.db"
set "PDV_ADDR=0.0.0.0:2222"

echo.
echo Configurando o acesso seguro na rede local...
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0CONFIGURAR-SERVIDOR-LAN.ps1"
if errorlevel 1 (
  echo Nao foi possivel concluir a configuracao do Firewall.
  echo O acesso por outros computadores pode nao funcionar.
)

REM Registra o servidor para iniciar automaticamente no proximo login do Windows.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0REGISTRAR-INICIALIZACAO.ps1"

echo.
echo O MARKYS PDV sera aberto em uma janela propria.
echo Na primeira execucao, escolha se este computador sera servidor ou cliente.
echo Para o computador principal, mantenha o aplicativo aberto durante o uso da loja.
echo.

start "" "MARKYS-PDV-windows-amd64.exe"
if errorlevel 1 (
  echo.
  echo Nao foi possivel iniciar o aplicativo MARKYS PDV.
  pause
)
endlocal
