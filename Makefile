-include .env
export

SWAG := go run github.com/swaggo/swag/cmd/swag@v1.16.6

.PHONY: help db-up up down logs run migrate-up migrate-down seed fresh backup restore check swag fmt vet test test-integration build docker-build

help: ## Tampilkan daftar perintah
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(firstword $(MAKEFILE_LIST)) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-18s %s\n", $$1, $$2}'

db-up: ## Jalankan PostgreSQL (port host 25432) dan tunggu sampai healthy
	docker compose up -d --wait postgres

up: ## Bangun image dan jalankan seluruh stack di container: Postgres, migrasi, aplikasi (http://localhost:8090)
	docker compose up -d --build --wait

down: ## Hentikan semua container (data tetap tersimpan di volume)
	docker compose down

logs: ## Ikuti log aplikasi
	docker compose logs -f app

run: db-up ## Jalankan API server di host (go run); Postgres di container, ai-backend harus sudah jalan (port 8000)
	go run ./cmd/server

migrate-up: db-up ## Terapkan semua migrasi
	go run ./cmd/migrate

migrate-down: db-up ## Batalkan 1 migrasi terakhir
	go run ./cmd/migrate -down 1

seed: db-up ## Isi data contoh (fiktif) untuk dev; aman diulang
	go run ./cmd/seed

# Perintah di bawah ini menjalankan psql/pg_dump DI DALAM container postgres, jadi tidak perlu memasang klien PostgreSQL.
PG_EXEC := docker compose exec -T postgres
BACKUP_DIR ?= .local/backup

fresh: db-up ## DEV SAJA: kosongkan database, migrasi dari nol, isi data contoh. Wajib CONFIRM=ya (semua data hilang)
	@[ "$(CONFIRM)" = "ya" ] || { echo "Semua data di database dev akan dihapus. Jalankan: make fresh CONFIRM=ya"; exit 1; }
	docker compose stop app
	$(PG_EXEC) sh -c 'psql -U "$$POSTGRES_USER" -d postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS \"$$POSTGRES_DB\" WITH (FORCE)" -c "CREATE DATABASE \"$$POSTGRES_DB\" OWNER \"$$POSTGRES_USER\""'
	docker compose up -d --build --wait
	docker compose --profile seed run --rm seed

backup: db-up ## Cadangkan database ke $(BACKUP_DIR)/medvoice-<waktu>.dump (format pg_dump -Fc)
	@mkdir -p $(BACKUP_DIR)
	$(PG_EXEC) sh -c 'pg_dump -U "$$POSTGRES_USER" -Fc "$$POSTGRES_DB"' > $(BACKUP_DIR)/medvoice-$$(date +%Y%m%d-%H%M%S).dump
	@ls -lh $(BACKUP_DIR) | tail -n 3

restore: db-up ## Pulihkan database dari cadangan: make restore FILE=.local/backup/xxx.dump CONFIRM=ya (isi sekarang ditimpa)
	@[ -f "$(FILE)" ] || { echo "Berkas cadangan tidak ada. Pakai: make restore FILE=<berkas .dump> CONFIRM=ya"; exit 1; }
	@[ "$(CONFIRM)" = "ya" ] || { echo "Isi database sekarang akan DITIMPA oleh $(FILE). Tambahkan CONFIRM=ya untuk melanjutkan."; exit 1; }
	docker compose stop app
	$(PG_EXEC) sh -c 'pg_restore -U "$$POSTGRES_USER" -d "$$POSTGRES_DB" --clean --if-exists --no-owner --exit-on-error' < $(FILE)
	docker compose up -d --wait

check: ## Semua pemeriksaan sebelum commit (sama dengan CI): format, vet, unit + integration test
	@out="$$(gofmt -l cmd internal)"; [ -z "$$out" ] || { echo "Belum diformat (make fmt):"; echo "$$out"; exit 1; }
	go vet ./...
	go vet -tags=integration ./...
	go test -count=1 -tags=integration ./...

swag: ## Generate dokumentasi OpenAPI ke folder docs/
	$(SWAG) fmt
	$(SWAG) init -g cmd/server/main.go -o docs --parseInternal

fmt: ## Format kode
	gofmt -w cmd internal migrations

vet: ## Analisis statis (unit & integration)
	go vet ./...
	go vet -tags=integration ./...

test: ## Unit test (tanpa database). Di Linux/CI tambahkan -race (butuh cgo)
	go test -count=1 ./...

test-integration: ## Unit + integration test (butuh TEST_DATABASE_URL ke PostgreSQL yang boleh dikosongkan)
	go test -count=1 -tags=integration ./...

build: ## Build binary ke bin/
	CGO_ENABLED=0 go build -trimpath -o bin/server ./cmd/server
	CGO_ENABLED=0 go build -trimpath -o bin/migrate ./cmd/migrate
	CGO_ENABLED=0 go build -trimpath -o bin/admin ./cmd/admin
	CGO_ENABLED=0 go build -trimpath -o bin/seed ./cmd/seed

docker-build: ## Build image container
	docker build -t medvoice-server .
