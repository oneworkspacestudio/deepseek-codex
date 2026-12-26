param(
  [Parameter(Mandatory)][ValidatePattern('^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.]+)?$')][string]$Version,
  [string]$Output = (Join-Path $PSScriptRoot 'dist'),
  [string]$Go = 'go'
)
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
  $env:GOOS = 'windows'
  $env:GOARCH = 'amd64'
  $env:CGO_ENABLED = '0'
  $env:GOTOOLCHAIN = 'local'
  New-Item -ItemType Directory -Force $Output | Out-Null
  $exe = Join-Path (Resolve-Path -LiteralPath $Output) 'MyAgent.exe'
  & $Go build -trimpath -mod=readonly -buildvcs=false -ldflags "-s -w -H=windowsgui -X main.version=$Version" -o $exe .
  if ($LASTEXITCODE -ne 0) { throw 'My Agent build failed' }
  $checksum = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
  "$checksum  MyAgent.exe" | Set-Content -Encoding ascii -LiteralPath (Join-Path $Output 'SHA256SUMS.txt')
} finally { Pop-Location }
