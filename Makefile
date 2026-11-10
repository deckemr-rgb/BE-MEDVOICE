-include .env
export

SWAG := go run github.com/swaggo/swag/cmd/swag@v1.16.6

.PHONY: help db-up up down logs run migrate-up migrate-down seed swag fmt vet test test-integration build docker-build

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
