# medvoice-server – Backend Go MedVoice

Backend utama MedVoice: **auth, rumah sakit & pengguna, kunci API, sesi konsultasi, review/persetujuan SOAP,
integrasi SIMRS (adapter), webhook, audit log**. Seluruh kecerdasan (STT Whisper, LLM, validator, pemetaan kode,
terminologi) ada di **`../ai-backend`** (Python) dan dipanggil lewat HTTP (`/ai/v1/*`, header `X-AI-Service-Key`).

```
browser / SIMRS ──► medvoice-server (Go, :8090) ──► ai-backend (Python, :8000) ──► STT (Whisper) + Ollama (LLM)
                          │
                          └─► PostgreSQL (:25432)
```

Struktur mengikuti `simrs-server`: `cmd/` (perakitan), `internal/features/<fitur>` (domain, dto, service, repository,
handler, route), `internal/pkg/` (infrastruktur lintas fitur), `migrations/` (SQL up/down, di-embed ke binary).

| Fitur       | Isi                                                                                          |
|-------------|----------------------------------------------------------------------------------------------|
| `auth`      | login (email/NIP/username + kata sandi), verifikasi kunci API / token setiap request, token widget |
| `users`     | profil, ganti kata sandi, manajemen pengguna (admin RS, superadmin lintas RS), tabel peran    |
| `tenant`    | rumah sakit (client), kunci API, webhook, origin CORS, adapter SIMRS, pengaturan, status sistem |
| `consult`   | sesi: consent → audio → pipeline (worker memanggil ai-backend) → review → SOAP → kode → kirim ke SIMRS; webhook outbox; retensi transkrip |
| `audit`     | audit log append-only: per sesi, per RS (admin), ekspor CSV                                   |
| `health`    | `/healthz`, `/readyz`                                                                        |

## Prasyarat

- Go 1.27+, Docker Desktop.
- **ai-backend sudah berjalan** (lihat `../ai-backend/README.md`), dengan `AI_SERVICE_KEY` di `.env`-nya.

## 1. Konfigurasi

```powershell
Copy-Item .env.example .env
```

Ganti semua `CHANGE_ME`: `POSTGRES_PASSWORD` (+ di `DATABASE_URL`), `JWT_SECRET` (≥32 karakter), `API_KEY_PEPPER`
(≥16), `AI_SERVICE_KEY` (**sama persis** dengan `ai-backend/.env`). Contoh membuat secret:

```powershell
python -c "import secrets; print(secrets.token_urlsafe(32))"
```

Port bawaan sengaja berbeda dari ai-backend (8000/5432/6379/11434) dan simrs-server (8080):

| Service   | Port host (127.0.0.1) |
|-----------|-----------------------|
| API Go    | 8090                  |
| Postgres  | 25432                 |

## 2. Menjalankan

### Opsi A – Docker (Postgres + migrasi + aplikasi)

```powershell
docker compose up -d --build        # http://localhost:8090/swagger/index.html
docker compose --profile seed run --rm seed   # data contoh (fiktif), opsional
docker compose logs -f app
```

Dari dalam container, ai-backend dicapai lewat `AI_BACKEND_URL_COMPOSE` (bawaan `http://host.docker.internal:8000`; sesuaikan port dengan `API_HOST_PORT` di `ai-backend/.env`, atau `http://IP:8000` bila layanan AI di server lain). `AI_BACKEND_URL` hanya dipakai `make run`.

### Opsi B – Development di host (`go run`), Postgres di Docker

```powershell
make migrate-up     # docker compose up postgres + migrasi
make seed           # opsional: RS & akun contoh
make run            # go run ./cmd/server  -> http://localhost:8090
```

Tanpa `make` (PowerShell): `docker compose up -d --wait postgres`, lalu muat `.env` ke environment dan
`go run ./cmd/migrate`, `go run ./cmd/seed`, `go run ./cmd/server`.

## 3. Akun contoh (hanya dev, dari `cmd/seed`)

| Login                        | Kata sandi        | Peran       |
|------------------------------|-------------------|-------------|
| superadmin@medvoice.example  | `SuperAdmin-2026` | superadmin  |
| admin@rs-saya.example        | `AdminRS-2026`    | admin RS    |
| budi@, sari@, fajar@rs-saya.example | `Dokter-2026` | dokter      |
| rina@, agus@rs-saya.example  | `StafRS-2026`     | perawat (antrean, rekam, edit SOAP; tanpa setujui/kirim) |
| dimas@rs-saya.example        | `StafRS-2026`     | pendaftaran (`visit:manage`) |
| yoga@rs-saya.example         | `StafRS-2026`     | admin_it (integrasi, pengaturan, log audit) |
| lina@rs-saya.example         | `StafRS-2026`     | auditor (`audit:read`) |
| tari@rs-saya.example         | `StafRS-2026`     | kepegawaian (`user:manage`) |

Role buatan di atas dibuat seeder di setiap rumah sakit contoh: `rs-saya`, `rs-medika-jakarta`, `rs-harapan-bandung`,
`rs-sehat-surabaya`, `rs-bunda-yogyakarta`, `rs-mitra-medan`, `klinik-pratama-makassar`. Selain `rs-saya`, tiap RS punya satu
admin (`admin@<nama>.example`, mis. `admin@sehat-surabaya.example`), satu atau dua dokter, dan beberapa staf; kata sandinya
sama per role. Daftar lengkap ada di `cmd/seed/main.go`.

Seeder juga membuat **sesi konsultasi contoh** untuk tiga pasien pertama tiap dokter (terkirim, perlu review, disetujui),
lengkap dengan transkrip, info klinis, draf SOAP, dan saran ICD-10, lewat repository yang sama dengan pipeline asli
(`cmd/seed/sessions.go`). Dengan begitu antrean, review SOAP, riwayat, dan pengiriman bisa dicoba tanpa menyalakan ai-backend.

**Tanpa ai-backend** server tetap bisa dipakai penuh selain fitur AI-nya: rekaman yang selesai gagal diproses dalam beberapa
detik (job `stt` berkode `ai_connect`), sesi menjadi `failed`, dan dokter mengisi SOAP manual lalu menyetujui dan mengirim
seperti biasa. Kode yang sudah disarankan (saran utama atau kandidatnya) tetap bisa diterima karena sudah tersimpan;
yang butuh ai-backend hanya transkripsi, analisis otomatis, pratinjau langsung, dan pencarian kode di luar saran (503 `AI_UNAVAILABLE`).
Mengulang dari nol (dev): hapus database lalu `make up` dan `docker compose --profile seed run --rm seed`.

Tanpa seed: `go run ./cmd/admin create-superadmin "Nama" -email x@y.id` (kata sandi dari env `ADMIN_PASSWORD` atau
dibuat acak dan ditampilkan sekali), lalu buat RS lewat `POST /api/v1/platform/hospitals`.

Aturan sesi login:

- **Kata sandi sementara wajib diganti.** Akun yang kata sandinya dipasang orang lain (admin, reset, `cmd/admin`) login
  dengan `must_change_password: true`; sampai `POST /me/password` berhasil, endpoint selain `/me`, `/me/password`, dan
  `/auth/logout` menjawab 403 `AUTH_PASSWORD_CHANGE_REQUIRED`. Akun dari `cmd/seed` dikecualikan.
- **Ganti/reset kata sandi mematikan semua token login** pengguna itu (termasuk token yang dipakai saat mengganti):
  klien harus login ulang.
- **`POST /auth/logout`** mencabut token yang dipakai request itu saja.
- **Sesi bergulir (`POST /auth/refresh`)**: token login yang masih berlaku ditukar dengan token baru bermasa berlaku penuh,
  dan token lama dicabut. Frontend memanggilnya di latar belakang setelah token melewati separuh masa berlakunya, selama
  pengguna masih aktif. Pengguna yang diam sampai tokennya habis harus login lagi, dan sesi apa pun berakhir setelah
  `SESSION_MAX_AGE` (bawaan 24 jam) sejak kata sandi dimasukkan (401 `AUTH_SESSION_EXPIRED`). Token widget tidak diperpanjang.
- **`DELETE /admin/users/{id}`** hanya untuk akun yang salah dibuat dan belum pernah login. Akun yang sudah dipakai atau
  punya riwayat kerja dijawab 409 `USER_IN_USE` (nonaktifkan saja); akun sendiri dan pengelola pengguna aktif terakhir
  juga tidak bisa dihapus.
- **Kunci akun**: gagal login `LOGIN_MAX_FAILURES` kali berturut-turut (bawaan 5) mengunci akun selama
  `LOGIN_LOCK_DURATION` (bawaan 15 menit) dengan 429 `AUTH_ACCOUNT_LOCKED`; admin membukanya lewat
  `POST /admin/users/{id}/unlock` (kata sandi tetap) atau reset kata sandi.
- **Lupa kata sandi**: `POST /auth/password-reset-requests` `{username}` dari halaman login (tanpa login, selalu 202).
  Tidak ada tautan atau token yang dikirim: admin RS melihatnya di `GET /admin/users/password-reset-requests`,
  memverifikasi identitas pemohon di luar sistem, lalu `.../{rid}/approve` (kata sandi sementara tampil sekali) atau
  `.../{rid}/reject` `{note}`. Permintaan lebih dari 24 jam tidak bisa disetujui. Superadmin memakai jalur yang sama di
  bawah `/platform/hospitals/{hid}/users`.

## 4. Alur API singkat

Semua respons berbentuk `{"data": ...}` atau `{"error": {"code","message","request_id"}}`. Prefix `/api/v1`.

1. `POST /auth/login` `{username, password}` → `access_token` (Bearer). Server RS memakai header `X-API-Key`.
2. `POST /sessions` `{no_rawat, consent:{given,recorded_by}}` (kunci API: tambah `doctor:{simrs_user_id,display_name}`).
3. `POST /sessions/{id}/audio` multipart `dokter` / `pasien` / `mixed`; pratinjau langsung: `POST /sessions/{id}/live`
   atau WebSocket `/sessions/{id}/live/ws` (pesan pertama `{"t":"auth","token":"..."}`).
4. `POST /sessions/{id}/finish` → worker: transkripsi + analisis via ai-backend → status `review` (pantau `GET /sessions/{id}`).
5. `GET /sessions/{id}/review` → `PUT /sessions/{id}/soap` → `POST /sessions/{id}/approve` → `POST /sessions/{id}/submit` (ke SIMRS lewat adapter).
6. Admin RS: `/admin/users`, `/admin/integration/*` (kunci API, webhook, origin, adapter, uji sambungan, pengiriman),
   `/admin/settings/*`, `/admin/audit`. Superadmin: `/platform/hospitals`, `/platform/system`.

Dokumentasi lengkap: `/swagger/index.html` (hasil `make swag`, berkas di `docs/`).

Webhook ke RS: `POST <webhook_url>` dengan header `X-MedVoice-Event`, `X-MedVoice-Timestamp`, `X-MedVoice-Signature`
(`sha256=HMAC(rahasia RS, "<timestamp>.<body>")`); rahasia dilihat di `GET /admin/integration/webhook-secret`.
Event: `session.processed`, `session.approved`, `session.submitted`.

## 5. Perintah pengembangan

```
make fmt vet test        # format, analisis statis, unit test
make test-integration    # + integration test (TEST_DATABASE_URL ke PostgreSQL kosong)
make swag                # generate ulang docs/ setelah mengubah anotasi/DTO
make migrate-down        # batalkan 1 migrasi terakhir
make check               # semua pemeriksaan sebelum commit (format, vet, unit + integration test); sama dengan CI
make fresh CONFIRM=ya    # DEV SAJA: kosongkan database, migrasi dari nol, isi data contoh
```

**CI** (`.github/workflows/ci.yml`) menjalankan hal yang sama pada setiap push dan pull request: `gofmt`, `go vet`,
test unit + integration dengan `-race` terhadap PostgreSQL, memastikan `docs/` tidak basi (`make swag`), build, dan build image.

**Akhir baris**: `.gitattributes` memaksa LF di semua sistem. Pada clone lama di Windows yang sudah telanjur CRLF
(`gofmt -l` menampilkan banyak berkas), jalankan sekali `git add --renormalize .` lalu `make fmt`.

### Cadangan dan pemulihan database

```
make backup                                              # -> .local/backup/medvoice-<waktu>.dump (pg_dump -Fc)
make restore FILE=.local/backup/<berkas>.dump CONFIRM=ya # menimpa isi database sekarang; aplikasi dihentikan sebentar
```

Keduanya berjalan di dalam container postgres (tidak perlu klien PostgreSQL di host). Folder `.local/` tidak ikut git.
Berkas cadangan berisi **data pasien dan hash kata sandi**: simpan terenkripsi, batasi aksesnya, dan uji pemulihannya
berkala. Di server sungguhan jadwalkan `make backup` (mis. cron harian) dan salin hasilnya ke tempat lain.

Integration test (`-tags integration`) butuh `TEST_DATABASE_URL`; contoh:

```powershell
$env:TEST_DATABASE_URL="postgres://medvoice:<pw>@localhost:25432/medvoice_test?sslmode=disable"
go test -count=1 -tags integration ./...
```

## 6. Adapter SIMRS

`internal/pkg/simrs`: antarmuka `Adapter` (`VerifyPatientAccess`, `SubmitSOAP`) + opsional `QueueLister`, `PatientLookup`.
Terpasang: `internal` (fitur `visits`): antrean dan data pasien dibaca dari database (`visit.unit`, `visit.entry`), tanpa
data bawaan di kode. Antrean diisi dua jalan:

- Admin RS lewat `/admin/units` dan `/admin/visits` (daftar per tanggal, tambah, ubah, batalkan).
- SIMRS lewat kunci API: `POST /visits/sync` `{items:[{no_rawat, unit, doctor_simrs_id, patient_name, patient_rm, sex,
  birth_date, ...}]}` (disimpan menurut `no_rawat`; butir yang salah dilaporkan per indeks).

Dokter melihat kunjungannya hari ini di `GET /queue`. Kunjungan terdaftar hanya bisa dibuka dokter yang ditugaskan;
nomor rawat yang belum terdaftar tetap boleh (sesi manual). Karena tidak ada sistem luar, "kirim ke SIMRS" pada adapter
ini hanya menandai SOAP final sebagai tersimpan. `cmd/seed` mengisi unit dan antrean contoh hari ini ke database.

Adapter tiruan untuk unit test ada di `internal/pkg/simrs/simrstest` dan tidak didaftarkan di server. `SatuSehat` (FHIR)
tersedia tetapi belum terdaftar karena butuh `RefsResolver` dari SIMRS (ID Patient/Encounter/Practitioner); daftarkan di
`cmd/server/wiring.go` bila sudah ada. Adapter menerima RS yang dilayani lewat `simrs.ClientFrom(ctx)`.

## 7. Log, pelacakan error, dan audit

- **Log aplikasi**: `log/slog` ke stdout (JSON di production, teks di development). Tiap request tercatat dengan `request_id`,
  pola rute, status, latency, IP, serta `client_id`, `user_id`, dan `auth` (user/api_key). Query string, nama, dan email tidak dicatat.
- **Pelacakan error (opsional)**: isi `SENTRY_DSN` (Sentry cloud atau self-hosted). Setiap log berlevel Error dan setiap panic ikut
  terkirim; body, query, header, cookie, dan IP tidak pernah dikirim, dan pesan dibersihkan dari token, kunci API, email, serta
  nomor panjang (`internal/pkg/observability`). DSN kosong = nonaktif.
- **Audit**: perubahan dicatat di transaksi yang sama oleh service masing-masing. Pembukaan daftar kunjungan pasien oleh admin
  dicatat sebagai `visit.list_viewed` (tanggal dan jumlah saja), paling sering sekali per 5 menit per pengguna dan tanggal.
- **Retensi data kunjungan**: `visit.entry` (identitas pasien) yang tanggalnya lebih tua dari masa simpan RS (atau
  `TRANSCRIPT_RETENTION_DAYS`) dihapus berkala oleh worker bersama transkrip; audit `visit.purged` mencatat jumlahnya.
- **Superadmin dan data klinis**: tanpa konteks rumah sakit, superadmin hanya memegang izin platform, jadi rute sesi,
  antrean, review, dan pencarian kode menjawab 403 `FORBIDDEN`; di dalam sebuah RS ia memegang semua izin RS itu (lihat RBAC di bawah).

## 8. Hak akses (RBAC berbasis izin)

Rute memeriksa **izin** (`middleware.RequirePermission("soap:approve")`), bukan peran. Peran hanyalah kumpulan izin di
`account.role_permission`; satu pengguna satu peran. Izin dimuat dari database di setiap request, jadi perubahan langsung berlaku.

| Izin | Untuk |
|---|---|
| `queue:view`, `session:record`, `session:read`, `soap:edit`, `soap:approve`, `soap:submit` | kerja klinis (dokter) |
| `visit:manage`, `user:manage`, `role:manage`, `integration:manage`, `settings:manage`, `audit:read` | administrasi rumah sakit |
| `hospital:manage`, `system:read` | platform (superadmin) |

- **Peran bawaan** (`dokter`, `admin`, `superadmin`) terkunci. **Peran buatan RS** dikelola lewat `/admin/roles` (izin
  `role:manage`): mis. perawat yang boleh merekam tetapi tidak menyetujui, atau auditor yang hanya membaca log audit.
  Role dibuat dengan `name` (kode: huruf kecil, angka, garis bawah; unik per RS; tidak bisa diubah), `label`, dan
  `description`; `permissions` boleh kosong saat dibuat lalu diatur lewat `PUT /admin/roles/{code}` (pola SIMRS:
  buat role dulu, centang izinnya kemudian).
- **Tanpa eskalasi**: izin administratif hanya bisa diberikan (ke peran atau lewat pemasangan peran) oleh orang yang
  memegangnya sendiri; izin klinis bebas diberikan (`Principal.CanGrant`, 403 `ROLE_ESCALATION`).
- **Kunci API** memegang set tetap `session:record`, `session:read`, `soap:submit`; **token widget** memegang irisan izin
  pemiliknya dengan izin klinis satu sesi.
- **Pengelola terakhir**: setiap client harus tetap punya minimal satu pengguna aktif ber-izin `user:manage`; dijaga service
  dan trigger database (`users_last_manager`).
- `GET /me` mengembalikan `permissions`; frontend menampilkan menu dan tombol menurut daftar itu.
- **Superadmin bekerja di dalam RS**: pengelola platform (`hospital:manage`) mengirim header `X-MedVoice-Hospital: <id RS>`
  untuk bekerja sebagai pengelola penuh RS itu: seluruh endpoint `/admin/*` dan klinis berlaku atas data RS tersebut,
  dengan seluruh izin rumah sakit. Pelaku tetap akun superadmin, jadi tindakannya tercatat atas namanya di audit RS itu.
  Pengguna lain yang mengirim header ini ditolak (403 `HOSPITAL_CONTEXT_FORBIDDEN`); kunci API dan token widget mengabaikannya.
  Tanpa header, superadmin hanya memegang izin platform (tanpa data pasien). Peran RS juga bisa dikelola lewat
  `/platform/hospitals/{hid}/roles`.

## Troubleshooting

- **`config: env wajib belum diisi`** → isi `JWT_SECRET`, `API_KEY_PEPPER`, `AI_SERVICE_KEY`, `DATABASE_URL`.
- **Pipeline gagal `ai_connect`** → ai-backend belum jalan / `AI_BACKEND_URL` salah / `AI_SERVICE_KEY` beda (401 → `ai_http_401`).
- **Port bentrok** → ubah `API_HOST_PORT` / `POSTGRES_HOST_PORT` di `.env`.
- **CORS 403** → origin frontend harus ada di `CORS_ALLOWED_ORIGINS` atau di origin RS (`PUT /admin/integration/origins`).
