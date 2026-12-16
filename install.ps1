# Installs kblite (kb.exe) from the latest GitHub release.
#   irm https://raw.githubusercontent.com/rateau/kblite/main/install.ps1 | iex
# $env:KBLITE_VERSION picks a version, $env:KBLITE_INSTALL_DIR the destination
# (default: %LOCALAPPDATA%\kblite\bin, added to the user PATH).
$ErrorActionPreference = "Stop"
$repo = "rateau/kblite"
$dest = if ($env:KBLITE_INSTALL_DIR) { $env:KBLITE_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "kblite\bin" }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
  "AMD64" { "amd64" }
  "ARM64" { "arm64" }
  default { throw "kblite: unsupported processor $env:PROCESSOR_ARCHITECTURE" }
}

$tag = $env:KBLITE_VERSION
if (-not $tag) {
  $tag = (Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest").tag_name
}
$name = "kblite_$($tag.TrimStart('v'))_windows_$arch"
$base = "https://github.com/$repo/releases/download/$tag"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "Downloading kblite $tag for windows/$arch..."
  Invoke-WebRequest "$base/$name.zip" -OutFile "$tmp\$name.zip"
  Invoke-WebRequest "$base/checksums.txt" -OutFile "$tmp\checksums.txt"
  $line = Get-Content "$tmp\checksums.txt" | Where-Object { $_ -match " $([regex]::Escape("$name.zip"))$" }
  if (-not $line) { throw "kblite: no checksum for $name.zip" }
  $expected = ($line -split ' ')[0]
  $actual = (Get-FileHash "$tmp\$name.zip" -Algorithm SHA256).Hash.ToLower()
  if ($expected -ne $actual) { throw "kblite: checksum mismatch, aborting" }
  Expand-Archive "$tmp\$name.zip" -DestinationPath $tmp
  New-Item -ItemType Directory -Force -Path $dest | Out-Null
  Copy-Item "$tmp\$name\kb.exe" (Join-Path $dest "kb.exe") -Force
} finally {
  Remove-Item -Recurse -Force $tmp
}

$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not ($userPath -split ';' | Where-Object { $_ -eq $dest })) {
  [Environment]::SetEnvironmentVariable("Path", "$userPath;$dest", "User")
  Write-Host "Added $dest to your PATH (open a new terminal)."
}
Write-Host "Installed $dest\kb.exe"
Write-Host ""
Write-Host "Next steps: kb init, kb model pull (optional), kb setup, kb doctor"
