# Install atau update Vaultory sebagai Windows service dari checkout git ini.
#
# Pemakaian (PowerShell/Windows PowerShell 5.1 sebagai Administrator):
#   powershell -ExecutionPolicy Bypass -File scripts\deploy.ps1 [-Action auto|install|update] [-NoPull] [-Force] [-SkipWeb]
#     auto (default)  "install" bila layanan belum ada, selain itu "update".
#     install         buat folder + config + ACL, pasang binary, daftarkan layanan, start.
#     update          git pull --ff-only, build, stop layanan, ganti binary, start; rollback bila gagal start.
#     -NoPull         jangan git pull.   -Force  build dan pasang ulang walau versi sama.
#     -SkipWeb        pakai web\dist yang sudah ada (lewati npm).
#
# Prasyarat: git, go, node/npm (kecuali -SkipWeb). Tata letak mengikuti docs/deployment.md:
#   C:\Program Files\Vaultory\vaultory.exe, C:\ProgramData\Vaultory\{config.yaml, data}.
[CmdletBinding()]
param(
  [ValidateSet("auto", "install", "update")][string]$Action = "auto",
  [switch]$NoPull,
  [switch]$Force,
  [switch]$SkipWeb
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$ServiceName = "Vaultory"
$InstallDir = Join-Path $env:ProgramFiles "Vaultory"
$DataDir = Join-Path $env:ProgramData "Vaultory"
$Exe = Join-Path $InstallDir "vaultory.exe"
$Config = Join-Path $DataDir "config.yaml"

function Invoke-Native {
  param([string]$Exe, [string[]]$Arguments)
  & $Exe @Arguments
  if ($LASTEXITCODE -ne 0) { throw "'$Exe $($Arguments -join ' ')' failed with exit code $LASTEXITCODE" }
}

function Write-Step([string]$msg) { Write-Host "==> $msg" }

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw "Jalankan dari PowerShell sebagai Administrator."
}
foreach ($tool in @("git", "go")) {
  if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) { throw "'$tool' tidak ada di PATH" }
}
if (-not $SkipWeb -and -not (Get-Command npm -ErrorAction SilentlyContinue)) { throw "'npm' tidak ada di PATH (atau pakai -SkipWeb)" }

$root = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
Set-Location -LiteralPath $root

$svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($Action -eq "auto") { $Action = if ($svc) { "update" } else { "install" } }
if ($Action -eq "update" -and -not $svc) { throw "Layanan belum terpasang; jalankan -Action install" }
if ($Action -eq "install" -and $svc) { throw "Layanan sudah terpasang; gunakan -Action update" }

# --- git pull (hanya saat update) ---
if ($Action -eq "update" -and -not $NoPull) {
  Write-Step "git pull --ff-only"
  Invoke-Native "git" @("pull", "--ff-only")
}

$version = "dev"
try {
  $described = (& git describe --tags --always --dirty 2>$null)
  if ($LASTEXITCODE -eq 0 -and $described) { $version = "$described".Trim() }
} catch { }

if ($Action -eq "update" -and -not $Force -and (Test-Path -LiteralPath $Exe)) {
  $current = ""
  try { $current = ((& $Exe -version 2>$null) -split "\s+")[1] } catch { }
  if ($current -eq $version) {
    Write-Step "sudah versi $version; tidak ada yang perlu diperbarui (gunakan -Force untuk memaksa)"
    return
  }
  Write-Step "update: $current -> $version"
}

# --- build (layanan lama tetap berjalan selama build) ---
if (-not $SkipWeb) {
  Write-Step "frontend (npm ci, build)"
  Push-Location -LiteralPath (Join-Path $root "web")
  try {
    Invoke-Native "npm" @("ci")
    Invoke-Native "npm" @("run", "build")
  } finally { Pop-Location }
}
if (-not (Test-Path -LiteralPath (Join-Path $root "web\dist\index.html"))) {
  throw "web\dist\index.html tidak ada; build frontend gagal atau dilewati"
}
if (-not (Test-Path -LiteralPath (Join-Path $root "web\dist\.gitkeep"))) {
  throw "web\dist\.gitkeep hilang setelah build frontend"
}

Write-Step "go build ($version)"
$newExe = Join-Path ([System.IO.Path]::GetTempPath()) ("vaultory-" + [guid]::NewGuid().ToString("N") + ".exe")
$savedCgo = $env:CGO_ENABLED
try {
  $env:CGO_ENABLED = "0"
  Invoke-Native "go" @("build", "-trimpath", "-ldflags", "-s -w -X main.version=$version", "-o", $newExe, "./cmd/vaultory")
} finally {
  if ($null -eq $savedCgo) { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $savedCgo }
}

function Wait-ServiceStatus([string]$status, [int]$seconds) {
  try { (Get-Service -Name $ServiceName).WaitForStatus($status, [TimeSpan]::FromSeconds($seconds)); $true } catch { $false }
}

# Berjalan stabil: Running dan tetap Running beberapa detik (galat start kerap muncul sesudah status Running).
function Test-ServiceStable {
  if (-not (Wait-ServiceStatus "Running" 30)) { return $false }
  Start-Sleep -Seconds 5
  return ((Get-Service -Name $ServiceName).Status -eq "Running")
}

# Kunci ACL pakai SID agar tidak bergantung bahasa Windows: SYSTEM, Administrators, Users.
function Set-Acl-Locked([string]$path, [bool]$usersReadExecute) {
  $grants = @("*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F")
  if ($usersReadExecute) { $grants += "*S-1-5-32-545:(OI)(CI)RX" }
  Invoke-Native "icacls" (@($path, "/inheritance:r", "/grant:r") + $grants)
}

try {
  if ($Action -eq "install") {
    Write-Step "siapkan folder, config, dan ACL"
    New-Item -ItemType Directory -Force -Path $InstallDir, $DataDir | Out-Null
    if (-not (Test-Path -LiteralPath $Config)) {
      # data_dir harus absolut: working directory layanan adalah folder executable.
      $yaml = "data_dir: '$DataDir'`n"
      [System.IO.File]::WriteAllText($Config, $yaml, (New-Object System.Text.UTF8Encoding($false)))
    } else {
      Write-Step "config sudah ada, tidak ditimpa: $Config"
    }
    # ACL dikunci SEBELUM start pertama (master.key dibuat saat itu).
    Set-Acl-Locked $DataDir $false
    Set-Acl-Locked $InstallDir $true
    Copy-Item -LiteralPath $newExe -Destination $Exe -Force

    Write-Step "daftarkan layanan"
    $binPath = "`"$Exe`" --config `"$Config`""
    New-Service -Name $ServiceName -BinaryPathName $binPath -DisplayName "Vaultory backup service" -StartupType Automatic | Out-Null
    Invoke-Native "sc.exe" @("failure", $ServiceName, "reset=", "86400", "actions=", "restart/5000/restart/5000/restart/60000")
    Invoke-Native "sc.exe" @("failureflag", $ServiceName, "1")

    Write-Step "start layanan"
    Start-Service -Name $ServiceName
    if (-not (Test-ServiceStable)) {
      throw "layanan tidak berjalan stabil setelah start; periksa $DataDir\vaultory.log dan Event Viewer"
    }
    Write-Step "selesai: Vaultory $version berjalan. Log: $DataDir\vaultory.log"
    Write-Step "Backup master key ($DataDir\master.key) secara terpisah; lihat docs\deployment.md"
    return
  }

  # --- update ---
  Write-Step "hentikan layanan"
  if ((Get-Service -Name $ServiceName).Status -ne "Stopped") {
    Stop-Service -Name $ServiceName -ErrorAction Stop
    if (-not (Wait-ServiceStatus "Stopped" 90)) { throw "layanan tidak berhenti dalam 90 detik" }
  }
  $prev = "$Exe.prev"
  Copy-Item -LiteralPath $Exe -Destination $prev -Force
  Copy-Item -LiteralPath $newExe -Destination $Exe -Force

  Write-Step "start layanan"
  $ok = $true
  try { Start-Service -Name $ServiceName; $ok = Test-ServiceStable } catch { $ok = $false }
  if ($ok) {
    Write-Step "selesai: Vaultory $version berjalan (binary lama disimpan di $prev)"
  } else {
    Write-Warning "layanan gagal start dengan versi baru; rollback ke binary sebelumnya"
    try { Stop-Service -Name $ServiceName -Force -ErrorAction SilentlyContinue; Wait-ServiceStatus "Stopped" 60 | Out-Null } catch { }
    Copy-Item -LiteralPath $prev -Destination $Exe -Force
    Start-Service -Name $ServiceName
    throw "update gagal; versi sebelumnya dipulihkan. Periksa $DataDir\vaultory.log."
  }
} finally {
  Remove-Item -LiteralPath $newExe -Force -ErrorAction SilentlyContinue
}
