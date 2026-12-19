#!/usr/bin/env bash
# Install atau update Vaultory sebagai layanan systemd di Linux, dari checkout git ini.
#
# Pemakaian: scripts/deploy.sh [install|update] [--no-pull] [--force] [--skip-web]
#   (tanpa perintah) otomatis: "install" bila layanan belum terpasang, selain itu "update".
#   install     buat user, direktori, config, unit systemd; pasang binary; enable + start.
#   update      git pull --ff-only, build, hentikan layanan, ganti binary, start; rollback bila gagal start.
#   --no-pull   jangan git pull (pakai kode yang ada).
#   --force     build dan pasang ulang walau versi sudah sama.
#   --skip-web  pakai web/dist yang sudah ada (lewati npm).
#
# Jalankan sebagai user biasa yang memiliki checkout (langkah git/build berjalan sebagai user itu); perintah
# yang butuh root memakai sudo. Prasyarat: git, go, node/npm (kecuali --skip-web), systemd.
# Lihat docs/deployment.md untuk detail izin, ReadWritePaths, dan master key.
set -euo pipefail

SERVICE=vaultory
BIN=/usr/local/bin/vaultory
CONF_DIR=/etc/vaultory
CONF=$CONF_DIR/config.yaml
UNIT=/etc/systemd/system/vaultory.service
DATA_DIR=/var/lib/vaultory

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

cmd=auto; pull=1; force=0; skip_web=0
for arg in "$@"; do
  case "$arg" in
    install|update|auto) cmd="$arg" ;;
    --no-pull) pull=0 ;;
    --force) force=1 ;;
    --skip-web) skip_web=1 ;;
    -h|--help) sed -n '2,15p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "argumen tidak dikenal: $arg (lihat --help)" >&2; exit 2 ;;
  esac
done

SUDO=""
[[ $EUID -ne 0 ]] && SUDO="sudo"

log() { echo "==> $*"; }
die() { echo "error: $*" >&2; exit 1; }

command -v systemctl >/dev/null || die "systemd tidak ditemukan"
for tool in git go; do command -v "$tool" >/dev/null || die "'$tool' tidak ada di PATH"; done
if [[ $skip_web -eq 0 ]]; then command -v npm >/dev/null || die "'npm' tidak ada di PATH (atau pakai --skip-web)"; fi

installed=0
[[ -f $UNIT || -x $BIN ]] && installed=1
if [[ $cmd == auto ]]; then
  [[ $installed -eq 1 ]] && cmd=update || cmd=install
fi
if [[ $cmd == update && $installed -eq 0 ]]; then die "layanan belum terpasang; jalankan 'install'"; fi

# --- git pull (hanya saat update) ---
if [[ $cmd == update && $pull -eq 1 ]]; then
  log "git pull --ff-only"
  git pull --ff-only
fi

version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"

if [[ $cmd == update && $force -eq 0 && -x $BIN ]]; then
  current="$("$BIN" -version 2>/dev/null | awk '{print $2}' || true)"
  if [[ "$current" == "$version" ]]; then
    log "sudah versi $version; tidak ada yang perlu diperbarui (gunakan --force untuk memaksa)"
    exit 0
  fi
  log "update: ${current:-?} -> $version"
fi

# --- build (layanan lama tetap berjalan selama build) ---
if [[ $skip_web -eq 0 ]]; then
  log "frontend (npm ci, build)"
  (cd web && npm ci && npm run build)
fi
[[ -f web/dist/index.html ]] || die "web/dist/index.html tidak ada; build frontend gagal atau dilewati"
[[ -f web/dist/.gitkeep ]] || die "web/dist/.gitkeep hilang setelah build frontend"

log "go build ($version)"
new_bin="$(mktemp "${TMPDIR:-/tmp}/vaultory.XXXXXX")"
trap 'rm -f "$new_bin"' EXIT
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${version}" -o "$new_bin" ./cmd/vaultory

install_unit() {
  if ! cmp -s deploy/vaultory.service "$UNIT" 2>/dev/null; then
    log "pasang unit systemd"
    $SUDO install -m 0644 deploy/vaultory.service "$UNIT"
    $SUDO systemctl daemon-reload
  fi
}

install_binary() { # atomik: tulis ke file sementara lalu rename
  $SUDO install -m 0755 "$new_bin" "$BIN.new"
  $SUDO mv -f "$BIN.new" "$BIN"
}

wait_active() {
  for _ in 1 2 3 4 5 6; do
    sleep 1
    $SUDO systemctl is-active --quiet "$SERVICE" || return 1
  done
}

if [[ $cmd == install ]]; then
  log "siapkan user, direktori, dan config"
  id vaultory >/dev/null 2>&1 || \
    $SUDO useradd --system --user-group --home-dir "$DATA_DIR" --shell /usr/sbin/nologin vaultory
  $SUDO install -d -o vaultory -g vaultory -m 0700 "$DATA_DIR"
  $SUDO install -d -m 0755 "$CONF_DIR"
  if [[ ! -f $CONF ]]; then
    $SUDO install -m 0640 -g vaultory config.example.yaml "$CONF"
  else
    log "config sudah ada, tidak ditimpa: $CONF"
  fi
  install_binary
  install_unit
  log "enable + start"
  $SUDO systemctl enable --now "$SERVICE"
  if wait_active; then
    log "selesai: Vaultory $version berjalan. Log: journalctl -u $SERVICE -f"
    log "Backup master key ($DATA_DIR/master.key) secara terpisah; lihat docs/deployment.md"
  else
    $SUDO journalctl -u "$SERVICE" -n 30 --no-pager || true
    die "layanan tidak aktif setelah start"
  fi
  exit 0
fi

# --- update ---
log "hentikan layanan"
$SUDO systemctl stop "$SERVICE"
$SUDO cp -p "$BIN" "$BIN.prev"
install_binary
install_unit
log "start layanan"
$SUDO systemctl start "$SERVICE" || true
if wait_active; then
  log "selesai: Vaultory $version berjalan (binary lama disimpan di $BIN.prev)"
else
  echo "layanan gagal start dengan versi baru; rollback ke binary sebelumnya" >&2
  $SUDO journalctl -u "$SERVICE" -n 30 --no-pager || true
  $SUDO systemctl stop "$SERVICE" || true
  $SUDO mv -f "$BIN.prev" "$BIN"
  $SUDO systemctl start "$SERVICE" || true
  die "update gagal; versi sebelumnya dipulihkan. Perbaiki penyebabnya lalu jalankan ulang."
fi
