# Downloads the Speakeasy ceremony app for Windows, checks its SHA-256
# against the release's SHA256SUMS, and runs it.
#   irm @BASE_URL@/install.ps1 | iex
$ErrorActionPreference = 'Stop'
$base = '@BASE_URL@'
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$bin = "speakeasy-ceremony-windows-$arch.exe"
$dir = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory -Path $dir | Out-Null
try {
  Write-Host "Downloading the Speakeasy ceremony app (@VERSION@, windows $arch)..."
  Invoke-WebRequest -UseBasicParsing "$base/$bin" -OutFile "$dir\$bin"
  $sums = (Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS").Content
  $line = ($sums -split "`n") | Where-Object { $_ -match " $([regex]::Escape($bin))$" }
  $want = ($line -split ' ')[0]
  $got = (Get-FileHash -Algorithm SHA256 "$dir\$bin").Hash.ToLower()
  if (-not $want -or $want -ne $got) { throw 'The download does not match SHA256SUMS; not running it.' }
  & "$dir\$bin" @args
} finally {
  Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
}
