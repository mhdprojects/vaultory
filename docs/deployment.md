# Deployment Vaultory

Vaultory adalah satu binary (frontend ter-embed, SQLite pure Go, tanpa CGO). Binary rilis dibangun dengan
`scripts/build.sh` (Linux/macOS/Git Bash) atau `scripts/build.ps1` (Windows) ke `dist-release/`, bersama
`SHA256SUMS` (`sha256sum -c SHA256SUMS` untuk verifikasi).

## Prasyarat

- **Tool dump**: `pg_dump` (PostgreSQL) dan `mysqldump`/`mariadb-dump` (MySQL/MariaDB) harus ada di `PATH`
  proses Vaultory atau di `tool_dir` koneksi (path absolut). Versi klien harus **≥ versi server** database.
  Pada systemd, `PATH` layanan adalah PATH default systemd (`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin`);
  tool di lokasi lain → isi `tool_dir`.
- Port default `127.0.0.1:8080`. Untuk akses jaringan gunakan reverse proxy HTTPS (lihat di bawah).

## Konfigurasi dan master key

`config.yaml` (semua kunci opsional):

```yaml
server:
  listen: 127.0.0.1:8080
  public_url: https://vaultory.example.com   # wajib bila di belakang reverse proxy
data_dir: /var/lib/vaultory                  # default "data" relatif terhadap working directory
master_key_file: ""                          # default <data_dir>/master.key
worker:
  max_concurrent_jobs: 2
```

Override lewat environment: `VAULTORY_LISTEN`, `VAULTORY_DATA_DIR`, `VAULTORY_MASTER_KEY`.

Master key (32 byte, base64) mengenkripsi semua kredensial tersimpan (password database, kunci storage, token
OAuth). Sumbernya, berurutan:

1. env `VAULTORY_MASTER_KEY`;
2. file `master_key_file` (default `<data_dir>/master.key`);
3. bila file belum ada, dibuat otomatis (izin 0600) pada start pertama.

Membuat sendiri:

```bash
head -c32 /dev/urandom | base64 > /var/lib/vaultory/master.key
chown vaultory:vaultory /var/lib/vaultory/master.key && chmod 0600 /var/lib/vaultory/master.key
```

> **Peringatan:** kehilangan master key = seluruh kredensial tersimpan tidak dapat dibaca lagi (koneksi dan
> akun storage harus dibuat ulang). **Backup key secara terpisah** dari backup data_dir, di tempat yang aman.

## Instalasi Linux (systemd)

```bash
sudo useradd --system --home-dir /var/lib/vaultory --shell /usr/sbin/nologin vaultory
sudo install -m 0755 vaultory-<versi>-linux-amd64 /usr/local/bin/vaultory
sudo install -d -m 0755 /etc/vaultory
sudo install -m 0640 -g vaultory config.yaml /etc/vaultory/config.yaml
sudo install -m 0644 deploy/vaultory.service /etc/systemd/system/vaultory.service
sudo systemctl daemon-reload
sudo systemctl enable --now vaultory
journalctl -u vaultory -f        # log JSON aplikasi
```

Catatan unit (`deploy/vaultory.service`):

- Data di `/var/lib/vaultory` (`StateDirectory`, `VAULTORY_DATA_DIR` meng-override `data_dir` config).
- Rahasia opsional (`VAULTORY_MASTER_KEY=...`) di `/etc/vaultory/vaultory.env`, `root:root 0600` — jangan di unit.
- `ProtectSystem=strict`: **setiap folder tujuan akun storage lokal harus ditambahkan ke `ReadWritePaths=`**:
  ```bash
  sudo systemctl edit vaultory
  # [Service]
  # ReadWritePaths=/srv/backups /mnt/nas/vaultory
  ```
- Job backup file boleh membaca path mana pun (termasuk `/home`, `ProtectHome=read-only`), tetapi user `vaultory`
  harus punya izin baca (mis. `setfacl -R -m u:vaultory:rX /srv/app-data`).
- `TimeoutStopSec=60` di atas shutdown graceful (~35 detik terburuk); eksekusi yang berjalan ditandai
  *interrupted* dan dilanjutkan otomatis pada start berikutnya.

## Instalasi Windows (service)

Salin `vaultory-<versi>-windows-amd64.exe` sebagai `C:\vaultory\vaultory.exe` dan `config.yaml` ke
`C:\vaultory\`. Dari PowerShell/cmd **Administrator**:

```bat
sc.exe create Vaultory binPath= "C:\vaultory\vaultory.exe --config C:\vaultory\config.yaml" start= auto DisplayName= "Vaultory backup service"
sc.exe failure Vaultory reset= 86400 actions= restart/5000/restart/5000/restart/60000
sc.exe failureflag Vaultory 1
sc.exe start Vaultory
```

- Binary mendeteksi sendiri bahwa ia dijalankan oleh Service Control Manager; dari konsol ia tetap berjalan
  biasa (Ctrl-C untuk berhenti).
- Working directory layanan diatur ke folder executable, jadi path relatif (`--config`, `data_dir` default
  `data`) diselesaikan terhadap `C:\vaultory\`. Pakai path absolut bila data ditaruh di tempat lain.
- Log aplikasi (JSON) ditulis ke `<data_dir>\vaultory.log` (tanpa rotasi otomatis). Start/stop dan galat fatal
  (termasuk config tidak valid) juga dicatat di Event Viewer → Windows Logs → Application, sumber `Vaultory`.
  Agar pesan tampil rapi, daftarkan sumbernya sekali: `New-EventLog -LogName Application -Source Vaultory`.
- `sc.exe failureflag Vaultory 1` membuat recovery action juga berlaku saat layanan berhenti dengan kode
  galat (mis. port sudah dipakai), bukan hanya saat crash.
- Stop menunggu shutdown graceful hingga 60 detik. Catatan: saat Windows dimatikan, OS hanya memberi layanan
  waktu terbatas; eksekusi yang terpotong dipulihkan pada start berikutnya.
- Hapus layanan: `sc.exe stop Vaultory` lalu `sc.exe delete Vaultory`.
- Akun layanan default `LocalSystem`. Untuk akun dengan hak lebih kecil (`sc.exe config Vaultory obj= ...`),
  pastikan akun itu dapat menulis `data_dir` dan folder tujuan akun storage lokal, serta membaca sumber backup.

## Reverse proxy HTTPS

Biarkan Vaultory listen di `127.0.0.1` dan taruh proxy HTTPS di depannya. Contoh Caddy:

```
vaultory.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Set `server.public_url: https://vaultory.example.com`. Proxy harus meneruskan header
`X-Forwarded-Proto: https` (Caddy melakukannya otomatis; nginx: `proxy_set_header X-Forwarded-Proto $scheme;`)
agar cookie sesi ditandai `Secure`. Untuk nginx, matikan buffering pada `/api/v1/events` (SSE):
`proxy_buffering off;`.

## Google Drive OAuth

Di Google Cloud Console buat OAuth client (tipe *Web application*) dan daftarkan redirect URI:

```
<public_url>/api/v1/oauth/gdrive/callback
```

Tanpa `public_url`, URI dihitung dari `server.listen` (mis. `http://localhost:8080/api/v1/oauth/gdrive/callback`).
URI yang dipakai dicetak di log saat start (`google drive oauth redirect uri`).

## Lokasi data dan backup Vaultory sendiri

`data_dir` berisi:

| Path | Isi |
|---|---|
| `vaultory.db` (+ `-wal`, `-shm`) | database SQLite aplikasi (job, koneksi, akun, riwayat) |
| `master.key` | master key (bila tidak lewat env) |
| `staging/` | artifact backup sementara sebelum/selama upload; dibersihkan otomatis |
| `tmp/` | file kerja sementara |
| `vaultory.log` | log (hanya Windows service) |

Backup database aplikasi:

- paling sederhana: hentikan layanan, salin `vaultory.db*`, nyalakan lagi;
- tanpa downtime: `sqlite3 /var/lib/vaultory/vaultory.db ".backup '/srv/backups/vaultory-$(date +%F).db'"`.

Simpan backup database dan master key di lokasi berbeda — keduanya dibutuhkan untuk pemulihan.
