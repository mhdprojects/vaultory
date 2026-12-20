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

## Cara cepat: install dan update dengan script

Cara termudah: clone repo di server, lalu jalankan satu script. Script yang sama dipakai untuk install pertama
dan untuk setiap update; ia memilih sendiri (layanan belum ada → install, sudah ada → update).

Prasyarat tambahan di server (karena build dilakukan di server): `git`, `go` (versi sesuai `go.mod`), dan
`node`/`npm` (tidak perlu bila memakai `--skip-web`/`-SkipWeb`). Prasyarat tool dump di atas tetap berlaku.

### Linux (systemd) — `scripts/deploy.sh`

Jalankan sebagai user biasa yang memiliki checkout dan punya `sudo` (git dan build berjalan sebagai user itu,
hanya langkah pemasangan yang memakai sudo).

```bash
# Install pertama
git clone <url-repo> ~/vaultory && cd ~/vaultory
scripts/deploy.sh

# Update berikutnya (dari folder checkout yang sama)
scripts/deploy.sh
```

Yang dilakukan `install`: membuat user `vaultory`, `/var/lib/vaultory` dan `/etc/vaultory`, menyalin
`config.example.yaml` ke `/etc/vaultory/config.yaml` (bila belum ada), memasang binary ke
`/usr/local/bin/vaultory` dan unit systemd, lalu `enable --now`.

Yang dilakukan `update`: `git pull --ff-only` → build frontend dan binary (layanan lama masih berjalan) →
stop layanan → ganti binary (yang lama disimpan sebagai `/usr/local/bin/vaultory.prev`) → start → cek layanan
tetap aktif beberapa detik. Bila gagal start, binary lama dipulihkan otomatis dan script keluar dengan error.
Bila versi hasil build sama dengan yang terpasang, update dilewati.

Opsi: `--no-pull` (jangan git pull), `--force` (pasang ulang walau versi sama), `--skip-web` (pakai `web/dist`
yang ada). Bisa juga dipanggil eksplisit: `scripts/deploy.sh install` / `scripts/deploy.sh update`.

### Windows (service) — `scripts\deploy.ps1`

Buka **PowerShell sebagai Administrator** di folder checkout. Jangan clone ke folder yang dipakai sebagai
lokasi instalasi; binary dipasang ke `C:\Program Files\Vaultory` dan data ke `C:\ProgramData\Vaultory`.

```powershell
# Install pertama
git clone <url-repo> C:\src\vaultory; cd C:\src\vaultory
powershell -ExecutionPolicy Bypass -File scripts\deploy.ps1

# Update berikutnya (dari folder checkout yang sama)
powershell -ExecutionPolicy Bypass -File scripts\deploy.ps1
```

`install` membuat folder, `config.yaml` minimal (`data_dir` absolut), mengunci ACL **sebelum** start pertama,
mendaftarkan layanan `Vaultory` (auto start, restart otomatis saat gagal), lalu start. `update` melakukan
`git pull --ff-only`, build, stop, ganti binary (cadangan `vaultory.exe.prev`), start, dan rollback bila
layanan tidak stabil. Opsi: `-NoPull`, `-Force`, `-SkipWeb`, `-Action install|update`.

### Setelah install pertama

1. Buka `http://127.0.0.1:8080` (atau lewat reverse proxy) dan buat akun admin.
2. **Backup `master.key`** di tempat terpisah (lihat peringatan di bawah).
3. Sesuaikan config bila perlu (`/etc/vaultory/config.yaml` atau `C:\ProgramData\Vaultory\config.yaml`), mis.
   `server.public_url` di belakang reverse proxy, lalu restart layanan. Script tidak menimpa config yang ada.
4. Linux: tambahkan folder tujuan akun storage lokal ke `ReadWritePaths=` (lihat catatan unit di bawah).

### Catatan

- Update harus dijalankan dari checkout yang sama dan `git pull` memakai `--ff-only`: bila ada perubahan lokal
  yang konflik atau history menyimpang, pull gagal dan tidak ada yang berubah. Selesaikan dulu secara manual.
- Server harus bisa mengakses remote git (kredensial/SSH key milik user yang menjalankan script).
- Migrasi database berjalan otomatis saat layanan start versi baru. Eksekusi yang sedang berjalan saat stop
  ditandai *interrupted* dan dilanjutkan otomatis. Rollback binary tidak membatalkan migrasi, jadi backup
  `vaultory.db` (lihat bagian akhir) sebelum update besar.
- Config, `master.key`, dan data tidak disentuh oleh update; hanya binary (dan unit systemd di Linux) yang diganti.
- Langkah manual di bawah ini tetap berlaku bila Anda memakai binary rilis dari `scripts/build.*` tanpa
  build di server.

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

Membuat sendiri (Linux, setelah user `vaultory` dibuat — lihat instalasi di bawah):

```bash
sudo install -d -o vaultory -g vaultory -m 0700 /var/lib/vaultory
sudo -u vaultory sh -c 'umask 077; head -c32 /dev/urandom | base64 > /var/lib/vaultory/master.key'
```

Izin file Unix seperti 0600/0700 **tidak berlaku di Windows**; di sana akses ke `data_dir` dibatasi lewat ACL
(`icacls`, lihat instalasi Windows).

> **Peringatan:** kehilangan master key = seluruh kredensial tersimpan tidak dapat dibaca lagi (koneksi dan
> akun storage harus dibuat ulang). **Backup key secara terpisah** dari backup data_dir, di tempat yang aman.

## Instalasi Linux (systemd)

```bash
sudo useradd --system --user-group --home-dir /var/lib/vaultory --shell /usr/sbin/nologin vaultory
sudo install -d -o vaultory -g vaultory -m 0700 /var/lib/vaultory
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
  # ReadWritePaths=-/srv/backups -/mnt/nas/vaultory
  ```
  Awalan `-` membuat layanan tetap start bila path belum ada (mis. NAS belum di-mount).
- `UMask=0077`: file yang ditulis Vaultory — termasuk **file backup di tujuan akun storage lokal** — hanya
  dapat dibaca user `vaultory` (dan root). Bila proses/user lain perlu membacanya, beri ACL default pada folder
  tujuan (`setfacl -d -m u:<user>:rX /srv/backups`) atau longgarkan lewat `systemctl edit` (`UMask=0027` plus
  grup yang sesuai).
- `StartLimitIntervalSec=120`/`StartLimitBurst=5`: setelah 5 kali gagal start dalam 2 menit systemd berhenti
  mencoba; perbaiki penyebabnya lalu `sudo systemctl reset-failed vaultory && sudo systemctl start vaultory`.
- Job backup file boleh membaca path mana pun (termasuk `/home`, `ProtectHome=read-only`), tetapi user `vaultory`
  harus punya izin baca (mis. `setfacl -R -m u:vaultory:rX /srv/app-data`).
- `TimeoutStopSec=60` di atas shutdown graceful (~35 detik terburuk); eksekusi yang berjalan ditandai
  *interrupted* dan dilanjutkan otomatis pada start berikutnya.

### Permission folder storage lokal (Ubuntu/Linux)

Provider storage `local` membuat folder dengan mode `0700` dan file backup (ZIP) dengan mode `0600`
(`internal/storage/local/local.go`, konstanta `dirPerm`/`filePerm`). Mode file di-`chmod` eksplisit, jadi tidak
terpengaruh `UMask`. Artinya hanya user `vaultory` (dan root) yang bisa mengakses hasil backup. Langkah menyiapkan
folder tujuan, misalnya `/var/backups/vaultory`:

1. Pastikan user service. `deploy/vaultory.service` memakai `User=vaultory`; cek dengan
   `systemctl cat vaultory | grep -E '^(User|Group)'`.
2. Buat folder dan set owner. Folder yang sudah ada **tidak** diubah modenya oleh Vaultory, jadi set manual:
   ```bash
   sudo install -d -o vaultory -g vaultory -m 0700 /var/backups/vaultory
   ```
3. Izinkan penulisan di sandbox systemd (karena `ProtectSystem=strict`):
   ```bash
   sudo systemctl edit vaultory
   # [Service]
   # ReadWritePaths=-/var/backups/vaultory
   sudo systemctl daemon-reload && sudo systemctl restart vaultory
   ```
4. Untuk disk eksternal/NFS/NAS, pastikan mount tidak `ro` (`mount | grep /mnt/backup`) dan owner/permission di
   sisi mount mengizinkan user `vaultory` menulis.
5. Daftarkan akun storage Local di UI dengan base path tersebut, lalu klik **Test**. Test membuat folder dan menulis
   file uji sehingga langsung memverifikasi permission.
6. Verifikasi dari terminal:
   ```bash
   sudo -u vaultory touch /var/backups/vaultory/.tes && sudo -u vaultory rm /var/backups/vaultory/.tes && echo OK
   ls -ld /var/backups/vaultory      # drwx------ vaultory vaultory
   ls -l  /var/backups/vaultory      # -rw------- vaultory vaultory ... *.zip  (setelah backup pertama)
   ```

Troubleshooting:

| Gejala | Penyebab umum | Solusi |
|---|---|---|
| `permission denied` | Owner folder bukan `vaultory` | Ulangi langkah 2; cek `journalctl -u vaultory -n 50` |
| `read-only file system` | Path belum ada di `ReadWritePaths=`, atau mount `ro` | Langkah 3 dan 4 |
| Unit gagal start, status `226/NAMESPACE` | Path di `ReadWritePaths=` belum ada tanpa awalan `-` | Pakai `-/path` atau buat/mount foldernya |

Bila user/proses lain (mis. `rsync` dari user `backup`) perlu membaca hasil backup, mode `0700`/`0600` akan
menghalanginya. Pilihan paling sederhana: jalankan proses tersebut sebagai user `vaultory`, atau jalankan
`sudo` untuk membaca. Menambah grup/ACL pada folder saja **tidak cukup** karena file tetap `0600` (chmod eksplisit
menutup akses grup dan ACL); mengubah ini memerlukan perubahan `filePerm` di kode.

## Instalasi Windows (service)

Layanan berjalan sebagai `LocalSystem`, jadi folder binary dan data **wajib** dikunci. Jangan memasang di folder
baru langsung di bawah `C:\` (mis. `C:\vaultory\`): folder seperti itu mewarisi hak *Modify* untuk
*Authenticated Users*, sehingga user lokal mana pun dapat mengganti `vaultory.exe` (→ kode berjalan sebagai
SYSTEM) atau membaca `master.key` dan `vaultory.db`. Izin file seperti 0600 di kode **tidak** berpengaruh di
Windows; yang melindungi data hanyalah ACL folder.

Tata letak:

| Lokasi | Isi |
|---|---|
| `C:\Program Files\Vaultory\vaultory.exe` | binary |
| `C:\ProgramData\Vaultory\config.yaml` | config |
| `C:\ProgramData\Vaultory\` | `data_dir` (database, `master.key`, `staging\`, `tmp\`, `vaultory.log`) |

`config.yaml` harus memakai `data_dir` absolut (working directory layanan adalah folder executable, sehingga
default `data` akan berakhir di `Program Files`):

```yaml
data_dir: 'C:\ProgramData\Vaultory'
```

(atau set `VAULTORY_DATA_DIR`). Langkah dari **cmd.exe Administrator** (bukan PowerShell: `sc.exe` butuh tanda
kutip bersarang pada `binPath=` yang sulit diteruskan dari PowerShell 5.1):

```bat
mkdir "C:\Program Files\Vaultory" "C:\ProgramData\Vaultory"
copy vaultory-<versi>-windows-amd64.exe "C:\Program Files\Vaultory\vaultory.exe"
copy config.yaml "C:\ProgramData\Vaultory\config.yaml"

rem Kunci ACL SEBELUM start pertama (master.key dibuat saat itu). SID dipakai agar tidak bergantung bahasa
rem Windows: *S-1-5-18 = SYSTEM, *S-1-5-32-544 = Administrators, *S-1-5-32-545 = Users.
icacls "C:\ProgramData\Vaultory" /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F"
icacls "C:\Program Files\Vaultory" /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" "*S-1-5-32-545:(OI)(CI)RX"

sc.exe create Vaultory binPath= "\"C:\Program Files\Vaultory\vaultory.exe\" --config \"C:\ProgramData\Vaultory\config.yaml\"" start= auto DisplayName= "Vaultory backup service"
sc.exe failure Vaultory reset= 86400 actions= restart/5000/restart/5000/restart/60000
sc.exe failureflag Vaultory 1
sc.exe start Vaultory
```

Periksa hasilnya dengan `icacls "C:\ProgramData\Vaultory"`: hanya SYSTEM dan Administrators (plus akun layanan,
bila bukan LocalSystem) yang boleh tercantum. Ulangi `icacls` di atas bila folder data dipindah.

- Binary mendeteksi sendiri bahwa ia dijalankan oleh Service Control Manager; dari konsol ia tetap berjalan
  biasa (Ctrl-C untuk berhenti).
- Working directory layanan diatur ke folder executable (`C:\Program Files\Vaultory\`); karena itu `--config`
  dan `data_dir` selalu ditulis absolut seperti di atas.
- Log aplikasi (JSON) ditulis ke `<data_dir>\vaultory.log` (tanpa rotasi otomatis). Start/stop dan galat fatal
  (termasuk config tidak valid dan panic beserta stack) juga dicatat di Event Viewer → Windows Logs →
  Application, sumber `Vaultory`. Agar pesan tampil rapi, daftarkan sumbernya sekali dari **Windows PowerShell
  5.1 sebagai Administrator** (cmdlet ini tidak ada di PowerShell 7+):
  `New-EventLog -LogName Application -Source Vaultory`.
- `sc.exe failureflag Vaultory 1` membuat recovery action juga berlaku saat layanan berhenti dengan kode
  galat (mis. port sudah dipakai), bukan hanya saat crash.
- Stop menunggu shutdown graceful hingga 60 detik. Catatan: saat Windows dimatikan, OS hanya memberi layanan
  waktu terbatas; eksekusi yang terpotong dipulihkan pada start berikutnya.
- Hapus layanan: `sc.exe stop Vaultory` lalu `sc.exe delete Vaultory`.
- Akun layanan default `LocalSystem`. Untuk akun dengan hak lebih kecil, mis. virtual account
  `NT SERVICE\Vaultory` (tanpa password):
  ```bat
  sc.exe config Vaultory obj= "NT SERVICE\Vaultory"
  icacls "C:\ProgramData\Vaultory" /grant:r "NT SERVICE\Vaultory:(OI)(CI)M"
  ```
  Akun itu juga harus dapat menulis folder tujuan akun storage lokal dan membaca sumber backup file.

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
