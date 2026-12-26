param(
  [Parameter(Mandatory)][string]$Version,
  [Parameter(Mandatory)][string]$Output,
  [string]$Go = 'go'
)
$ErrorActionPreference = 'Stop'
& "$PSScriptRoot/build.ps1" -Version $Version -Output $Output -Go $Go
Push-Location $PSScriptRoot
try {
  $binary = Join-Path $Output 'MyAgent.exe'
  $lines = & $Go version -m $binary
  if ($LASTEXITCODE -ne 0) { throw 'Cannot read the compiled Go module inventory' }
  $dependencies = foreach ($line in $lines) {
    if ($line -match '^\s*dep\s+(\S+)\s+(\S+)\s+(\S+)') {
      [ordered]@{ type = 'library'; name = $Matches[1]; version = $Matches[2]; purl = "pkg:golang/$($Matches[1])@$($Matches[2])"; properties = @(@{name='go:sum';value=$Matches[3]}) }
    }
  }
  $modules = & $Go list -m -f '{{.Path}}|{{.Version}}|{{.Dir}}' all
  if ($LASTEXITCODE -ne 0) { throw 'Cannot locate compiled dependency notices' }
  $notices = [Text.StringBuilder]::new()
  [void]$notices.AppendLine('My Agent compiled dependency notices')
  foreach ($dependency in $dependencies) {
    $directory = ($modules | Where-Object { $_.StartsWith("$($dependency.name)|$($dependency.version)|") } | Select-Object -First 1).Split('|',3)[2]
    [void]$notices.AppendLine()
    [void]$notices.AppendLine("$($dependency.name) $($dependency.version)")
    $licenseFiles = @(Get-ChildItem -LiteralPath $directory -File | Where-Object { $_.Name -match '^(LICENSE|COPYING|NOTICE)(\..*)?$' } | Sort-Object Name)
    if (!$licenseFiles.Count) { throw "Missing license for $($dependency.name)" }
    foreach ($file in $licenseFiles) { [void]$notices.AppendLine([IO.File]::ReadAllText($file.FullName)) }
  }
  $goRoot = & $Go env GOROOT
  foreach ($file in @('LICENSE','PATENTS')) {
    [void]$notices.AppendLine("Go runtime $file")
    [void]$notices.AppendLine([IO.File]::ReadAllText((Join-Path $goRoot $file)))
  }
  [IO.File]::WriteAllText((Join-Path $Output 'THIRD-PARTY-LICENSES.txt'),$notices.ToString())
  $bom = [ordered]@{
    bomFormat='CycloneDX';specVersion='1.5';version=1
    metadata=@{component=@{type='application';name='My Agent';version=$Version}}
    components=@($dependencies)
  }
  [IO.File]::WriteAllText((Join-Path $Output 'sbom.cdx.json'),($bom | ConvertTo-Json -Depth 10))
  foreach ($name in @('LICENSE','NOTICE','README.md')) {
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot $name) -Destination $Output
  }
  $zipPath = Join-Path $Output 'MyAgent-windows-x64.zip'
  Compress-Archive -Path (Join-Path $Output 'MyAgent.exe'), (Join-Path $Output 'LICENSE'), (Join-Path $Output 'NOTICE'), (Join-Path $Output 'README.md'), (Join-Path $Output 'THIRD-PARTY-LICENSES.txt'), (Join-Path $Output 'sbom.cdx.json') -DestinationPath $zipPath -Force
  $sha = Get-FileHash -Algorithm SHA256 -LiteralPath $binary,$zipPath,(Join-Path $Output 'THIRD-PARTY-LICENSES.txt'),(Join-Path $Output 'sbom.cdx.json')
  $sha | ForEach-Object { "$($_.Hash.ToLowerInvariant())  $([IO.Path]::GetFileName($_.Path))" } | Set-Content -Encoding ascii -LiteralPath (Join-Path $Output 'SHA256SUMS.txt')
} finally { Pop-Location }
