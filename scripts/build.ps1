# Membangun frontend (web/dist, di-embed) lalu binary Go untuk linux/windows x amd64/arm64 ke .\dist-release,
# plus SHA256SUMS. SQLite memakai modernc.org/sqlite (pure Go), jadi CGO_ENABLED=0 dan cross-compile tanpa toolchain C.
#
# Pemakaian: powershell -ExecutionPolicy Bypass -File scripts\build.ps1 [-Version 1.2.3] [-SkipWeb]
# Kompatibel dengan Windows PowerShell 5.1 dan PowerShell 7.
[CmdletBinding()]
param(
  [string]$Version = $env:VERSION,
  [switch]$SkipWeb
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

# Perintah native tidak melempar exception saat gagal di PowerShell 5.1: periksa $LASTEXITCODE secara eksplisit.
function Invoke-Native {
  param([string]$Exe, [string[]]$Arguments)
  & $Exe @Arguments
  if ($LASTEXITCODE -ne 0) { throw "'$Exe $($Arguments -join ' ')' failed with exit code $LASTEXITCODE" }
}

$root = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
Set-Location -LiteralPath $root

if (-not $Version) {
  $Version = "dev"
  try {
    $described = (& git describe --tags --always --dirty 2>$null)
    if ($LASTEXITCODE -eq 0 -and $described) { $Version = "$described".Trim() }
  } catch { }
}

$outDir = Join-Path $root "dist-release"
$targets = @(@("linux", "amd64"), @("linux", "arm64"), @("windows", "amd64"), @("windows", "arm64"))

if (-not $SkipWeb) {
  Write-Host "==> frontend (npm ci, test, build)"
  Push-Location -LiteralPath (Join-Path $root "web")
  try {
    Invoke-Native "npm" @("ci")
    Invoke-Native "npm" @("test")
    Invoke-Native "npm" @("run", "build")
  } finally {
    Pop-Location
  }
}
if (-not (Test-Path -LiteralPath (Join-Path $root "web\dist\index.html"))) {
  throw "web\dist\index.html missing; frontend build failed or was skipped"
}
# Plugin Vite menulis ulang web/dist/.gitkeep; pastikan tetap ada agar checkout bersih tetap bisa di-embed.
if (-not (Test-Path -LiteralPath (Join-Path $root "web\dist\.gitkeep"))) {
  throw "web\dist\.gitkeep was removed by the frontend build"
}

if (Test-Path -LiteralPath $outDir) { Remove-Item -LiteralPath $outDir -Recurse -Force }
New-Item -ItemType Directory -Force -Path $outDir | Out-Null

$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
try {
  foreach ($t in $targets) {
    $os = $t[0]; $arch = $t[1]
    $ext = if ($os -eq "windows") { ".exe" } else { "" }
    $out = Join-Path $outDir "vaultory-$Version-$os-$arch$ext"
    Write-Host "==> go build $os/$arch"
    $env:GOOS = $os; $env:GOARCH = $arch; $env:CGO_ENABLED = "0"
    Invoke-Native "go" @("build", "-trimpath", "-ldflags", "-s -w -X main.version=$Version", "-o", $out, "./cmd/vaultory")
    Write-Host "built $out"
  }
} finally {
  foreach ($k in $saved.Keys) {
    if ($null -eq $saved[$k]) { Remove-Item -Path "Env:$k" -ErrorAction SilentlyContinue }
    else { Set-Item -Path "Env:$k" -Value $saved[$k] }
  }
}

Write-Host "==> checksums"
# Format sama dengan sha256sum (hash huruf kecil, dua spasi, nama file; LF) agar `sha256sum -c SHA256SUMS` jalan.
$lines = Get-ChildItem -LiteralPath $outDir -File -Filter "vaultory-*" | Sort-Object Name | ForEach-Object {
  "{0}  {1}" -f (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash.ToLowerInvariant(), $_.Name
}
$sums = Join-Path $outDir "SHA256SUMS"
[System.IO.File]::WriteAllText($sums, (($lines -join "`n") + "`n"), (New-Object System.Text.UTF8Encoding($false)))
Get-Content -LiteralPath $sums
Write-Host "done: $outDir (version $Version)"
