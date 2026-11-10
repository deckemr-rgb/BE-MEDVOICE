// Command migrate menerapkan atau membatalkan migrasi database.
//
//	go run ./cmd/migrate            # up
//	go run ./cmd/migrate -down 1    # batalkan 1 langkah terakhir
package main

import (
	"flag"
	"log/slog"
	"os"

	"medvoice-server/internal/pkg/database"
)

func main() {
	down := flag.Int("down", 0, "jumlah langkah migrasi yang dibatalkan (0 = jalankan up)")
	flag.Parse()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		slog.Error("DATABASE_URL wajib diisi")
		os.Exit(1)
	}

	var err error
	if *down > 0 {
		err = database.MigrateDown(url, *down)
	} else {
		err = database.MigrateUp(url)
	}
	if err != nil {
		slog.Error("migrasi gagal", "error", err)
		os.Exit(1)
	}
	slog.Info("migrasi selesai")
}
