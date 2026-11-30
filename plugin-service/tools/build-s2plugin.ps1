param(
  [Parameter(Mandatory = $true)][ValidateSet('image-generation', 'ai-relay')][string]$Plugin,
  [string]$Version = '0.1.0',
  [string]$Output = '',
  [string]$Sub2ApiRange = '>=0.1.0 <0.2.0'
)

$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$backendRoot = (Resolve-Path (Join-Path $root '..\backend')).Path
$goToolchain = if ($env:GOTOOLCHAIN) { $env:GOTOOLCHAIN } else { 'go1.27.0+auto' }
$pluginID = "sub2api.$Plugin"
$outputRoot = Join-Path $root 'dist'
if (-not $Output) { $Output = Join-Path $outputRoot "$Plugin-$Version.s2plugin" }
$work = Join-Path ([IO.Path]::GetTempPath()) ("sub2api-plugin-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path (Join-Path $work 'runtimes\windows-amd64'), (Join-Path $work 'runtimes\linux-amd64'), (Join-Path $work 'ui\assets') | Out-Null
try {
  $env:GOTOOLCHAIN = $goToolchain
  Push-Location $root
  $env:GOOS='windows'; $env:GOARCH='amd64'
  go build -o (Join-Path $work 'runtimes\windows-amd64\plugin.exe') .\cmd\webplugin
  if ($LASTEXITCODE -ne 0) { throw "WebPlugin Windows build failed" }
  $env:GOOS='linux'; $env:GOARCH='amd64'
  go build -o (Join-Path $work 'runtimes\linux-amd64\plugin') .\cmd\webplugin
  if ($LASTEXITCODE -ne 0) { throw "WebPlugin Linux build failed" }
  Remove-Item Env:GOOS,Env:GOARCH -ErrorAction SilentlyContinue
  Pop-Location
  Copy-Item (Join-Path $root "plugins\$Plugin\web\*") (Join-Path $work 'ui') -Recurse -Force
  $runtimePath = 'runtimes/windows-amd64/plugin.exe'
  $files = [ordered]@{}
  Get-ChildItem $work -File -Recurse | Where-Object { $_.Name -notin @('manifest.json', 'signature.json') } | ForEach-Object {
    $relative = $_.FullName.Substring($work.Length + 1).Replace('\', '/')
    $files[$relative] = (Get-FileHash $_.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
  }
  $manifest = [ordered]@{
    schema_version = 1; id = $pluginID; name = if ($Plugin -eq 'ai-relay') { 'AI Relay' } else { 'Image Generation' }; version = $Version
    description = "Sub2API $Plugin WebPlugin"; requires = [ordered]@{ sub2api = $Sub2ApiRange; plugin_protocol = 1; transport_api = 1; ui_bridge = 1 }
    type = 'web'; routes = @("/plugins/$Plugin"); capabilities = @([ordered]@{ id = 'web.application.v1' })
    permissions = @('host.auth.current_user.v1', 'host.storage.plugin_namespace.v1', 'host.storage.object_namespace.v1', 'host.gateway.openai.v1', 'host.proxy.resolve.v1')
    runtimes = [ordered]@{ 'windows-amd64' = [ordered]@{ path = $runtimePath }; 'linux-amd64' = [ordered]@{ path = 'runtimes/linux-amd64/plugin' } }; ui = [ordered]@{ entrypoint = 'ui/index.html' }; files = $files
  }
  $manifest | ConvertTo-Json -Depth 10 | Set-Content (Join-Path $work 'manifest.json') -Encoding utf8
  New-Item -ItemType Directory -Force -Path (Split-Path $Output) | Out-Null
  if (Test-Path $Output) { Remove-Item -LiteralPath $Output -Force }
  $zipOutput = [IO.Path]::ChangeExtension($Output, '.zip')
  if (Test-Path $zipOutput) { Remove-Item -LiteralPath $zipOutput -Force }
  Compress-Archive -Path (Join-Path $work '*') -DestinationPath $zipOutput -CompressionLevel Optimal
  Move-Item -LiteralPath $zipOutput -Destination $Output -Force
  Write-Output "Created unsigned package: $Output"
} finally { if (Test-Path $work) { Remove-Item -LiteralPath $work -Recurse -Force } }
