# CLAUDE.md — Panduan AI & developer untuk medvoice-server

Dokumen ini mengikat untuk asisten AI dan developer. Bila bertentangan dengan kebiasaan pribadi, dokumen ini menang.

## 1. Konteks

- Backend Go MedVoice, module `medvoice-server`. Pola kode mengikuti `simrs-server`.
- **Pembagian tanggung jawab**: server ini = auth, RS/pengguna, kunci API, sesi, review SOAP, integrasi SIMRS, webhook,
  audit. **ai-backend (Python)** = STT, LLM, validator, pemetaan kode, terminologi, training/model. Jangan memindahkan
  logika AI ke sini; tambahkan endpoint di `ai-backend/api/app/ai_api.py` dan panggil lewat `internal/pkg/aiclient`.
- Stack: Gin, pgx/v5, golang-migrate (migrasi di-embed), swaggo, testify, gorilla/websocket.
- Bahasa: komentar kode, pesan error ke pengguna, dan dokumentasi API dalam **bahasa Indonesia**; identifier, nama
  tabel/kolom, dan kode error dalam bahasa Inggris.

## 2. Arsitektur

```
cmd/server/            perakitan: main, router, wiring (adapter antar fitur)
cmd/{migrate,admin,seed,healthcheck}
internal/features/<f>/ satu fitur = satu paket: <f>.{domain,dto,service,repository,handler,route}.go (+ sub-area: consult.pipeline/worker/live)
internal/pkg/          infrastruktur lintas fitur (tanpa logika domain)
migrations/            SQL up/down berurutan; setiap fitur punya skema sendiri (tenant, account, consult, audit)
docs/                  hasil generate swag (jangan diedit tangan)
```

- Fitur **tidak boleh saling mengimpor**. Membaca data fitur lain: lewat SQL di repository. Menulis data fitur lain:
  lewat fungsi milik pemilik, dihubungkan dengan interface kecil di sisi pemakai + adapter di `cmd/server/wiring.go`.
  Tipe kontrak bersama ada di `internal/pkg/identity`.
- Konfigurasi hanya lewat `internal/pkg/config` (satu-satunya tempat `os.Getenv`); variabel baru wajib masuk `.env.example`.
- Respons selalu lewat `internal/pkg/response` (`Envelope`); error bisnis lewat `internal/pkg/apperror` dengan kode
  `FEATURE_REASON` dan pesan Indonesia. Kode error adalah kontrak dengan frontend.
- Hak akses: `middleware.RequireUser/RequireAPIKey/RequireRole`. Token widget (`SessionScope`) hanya untuk satu sesi.
- Audit: setiap perubahan bermakna dicatat lewat `auditlog.Recorder` **di transaksi yang sama**. Isi audit hanya
  metadata (id, versi, jumlah, kode): tidak pernah transkrip, SOAP, kata sandi, kunci, data pasien. Log juga tidak.

## 3. Database

- Migrasi `NNNNNN_nama.up.sql/.down.sql`, berurutan, tanpa celah, tidak mengedit migrasi yang sudah dipakai.
- Integritas di database (NOT NULL, CHECK, FK, UNIQUE, trigger). Audit log append-only (trigger); down-nya menolak bila ada data.
- Konkurensi: `database.WithTx`, `FOR UPDATE SKIP LOCKED` untuk antrean job/webhook.

## 4. Pengujian

- Unit test (tanpa DB): service dengan fake repo, middleware, pkg. Integration test (`-tags integration`) terhadap PostgreSQL
  (`TEST_DATABASE_URL`).
- Definisi selesai: `gofmt -l cmd internal` kosong, `go vet ./...`, `go test -race ./...`, `make swag` bila anotasi/DTO berubah.
- Jangan melonggarkan assertion atau menghapus test agar hijau; laporkan apa yang dijalankan dan apa yang belum.

## 5. Git

- Jangan commit/push tanpa diminta. Conventional Commits: `feat(consult): ...`, `fix(auth): ...`.
- Jangan commit `.env`, `.local/`, `bin/`.
