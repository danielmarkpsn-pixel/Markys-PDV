$ErrorActionPreference = "Stop"
$runtimeId = "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
$registryPaths = @(
  "HKLM:\\SOFTWARE\\WOW6432Node\\Microsoft\\EdgeUpdate\\Clients\\$runtimeId",
  "HKLM:\\SOFTWARE\\Microsoft\\EdgeUpdate\\Clients\\$runtimeId",
  "HKCU:\\Software\\Microsoft\\EdgeUpdate\\Clients\\$runtimeId"
)

function Test-WebView2Runtime {
  foreach ($path in $registryPaths) {
    try {
      $versionText = (Get-ItemProperty -LiteralPath $path -Name pv -ErrorAction Stop).pv
      $version = [version]::MinValue
      if ([version]::TryParse([string]$versionText, [ref]$version) -and $version -gt [version]"0.0.0.0") {
        return $true
      }
    } catch {
      # A chave pode não existir quando o Runtime ainda não está instalado.
    }
  }
  return $false
}

if (Test-WebView2Runtime) {
  Write-Host "WebView2 Runtime ja esta instalado."
  exit 0
}

$installer = Join-Path $PSScriptRoot "MicrosoftEdgeWebView2Setup.exe"
if (-not (Test-Path -LiteralPath $installer)) {
  Write-Error "Instalador do WebView2 nao encontrado no pacote MARKYS."
  exit 2
}

Write-Host "Instalando o componente Microsoft WebView2 (somente na primeira vez)..."
try {
  $process = Start-Process -FilePath $installer -ArgumentList @("/silent", "/install") -Wait -PassThru
  if ($process.ExitCode -ne 0 -and $process.ExitCode -ne 3010) {
    Write-Error "O instalador do WebView2 retornou o codigo $($process.ExitCode)."
    exit $process.ExitCode
  }
} catch {
  Write-Error "Nao foi possivel instalar o WebView2: $($_.Exception.Message)"
  exit 3
}

if (-not (Test-WebView2Runtime)) {
  Write-Error "A instalacao terminou, mas o WebView2 Runtime nao foi localizado. Verifique a conexao com a internet e tente novamente."
  exit 4
}

Write-Host "WebView2 Runtime instalado e pronto para uso."
exit 0
