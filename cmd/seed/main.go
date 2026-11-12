// Command seed mengisi data CONTOH (fiktif) untuk pengembangan: beberapa rumah sakit, superadmin, admin, dan dokter.
// HANYA untuk dev/data simulasi. Nama, email (.example), dan NIP di bawah ini rekaan, bukan orang sungguhan.
// Kata sandi di bawah ini terkenal (ada di repo): JANGAN dipakai di server sungguhan. Aman dijalankan berulang
// (akun yang sudah ada dilewati; kata sandinya tidak diubah).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

const (
	passSuperadmin = "SuperAdmin-2026"
	passAdmin      = "AdminRS-2026"
	passDoctor     = "Dokter-2026"
)

type hospital struct {
	name   string
	admin  users.CreateRequest
	doctor []users.CreateRequest
}

var hospitals = []hospital{
	{"rs-saya",
		users.CreateRequest{DisplayName: "Admin RS Saya", Email: "admin@rs-saya.example", NIP: "198001012010011001", Title: "Admin SIMRS"},
		[]users.CreateRequest{
			{DisplayName: "dr. Budi Santoso", Email: "budi@rs-saya.example", NIP: "198503152012011002", SimrsUserID: "D-0001", Title: "Dokter Umum"},
			{DisplayName: "dr. Sari Dewi, Sp.PD", Email: "sari@rs-saya.example", NIP: "198707202014032003", SimrsUserID: "D-0002", Title: "Sp.PD"},
		}},
	{"rs-medika-jakarta",
		users.CreateRequest{DisplayName: "Admin Medika", Email: "admin@medika-jakarta.example", NIP: "198202022011012004", Title: "Admin SIMRS"},
		[]users.CreateRequest{{DisplayName: "dr. Andi Pratama", Email: "andi@medika-jakarta.example", NIP: "199001012018011005", SimrsUserID: "D-0001", Title: "Dokter Umum"}}},
	{"rs-harapan-bandung",
		users.CreateRequest{DisplayName: "Admin Harapan", Email: "admin@harapan-bandung.example", NIP: "198303032012012006", Title: "Admin SIMRS"},
		[]users.CreateRequest{{DisplayName: "dr. Maya Kusuma", Email: "maya@harapan-bandung.example", NIP: "199102022019012007", SimrsUserID: "D-0001", Title: "Dokter Umum"}}},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run() error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL wajib diisi")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pool, err := database.NewPool(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	usersSvc := users.NewService(users.NewRepository(pool), audit.NewRepository(pool), nil)
	by := auditlog.Actor{Type: auditlog.ActorSystem}

	var platformID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM tenant.client WHERE is_platform`).Scan(&platformID); err != nil {
		return fmt.Errorf("client platform tidak ada: jalankan migrasi dulu (%w)", err)
	}
	if err := ensureUser(ctx, pool, usersSvc, by, platformID, users.CreateRequest{DisplayName: "Super Admin MedVoice", Email: "superadmin@medvoice.example",
		Role: "superadmin", Title: "Pengelola Platform", Password: passSuperadmin}); err != nil {
		return err
	}
	for _, h := range hospitals {
		var cid uuid.UUID
		err := pool.QueryRow(ctx, `INSERT INTO tenant.client (name, allowed_origins) VALUES ($1, $2) ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
			h.name, []string{"http://localhost:5173"}).Scan(&cid)
		if err != nil {
			return fmt.Errorf("client %s: %w", h.name, err)
		}
		a := h.admin
		a.Role, a.Password = "admin", passAdmin
		if err := ensureUser(ctx, pool, usersSvc, by, cid, a); err != nil {
			return err
		}
		for _, d := range h.doctor {
			d.Role, d.Password = "dokter", passDoctor
			if err := ensureUser(ctx, pool, usersSvc, by, cid, d); err != nil {
				return err
			}
		}
	}
	fmt.Println("seed selesai. Login (email + kata sandi):")
	fmt.Printf("  superadmin@medvoice.example / %s\n", passSuperadmin)
	fmt.Printf("  admin@rs-saya.example / %s\n", passAdmin)
	fmt.Printf("  budi@rs-saya.example / %s\n", passDoctor)
	return nil
}

func ensureUser(ctx context.Context, pool interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, svc users.Service, by auditlog.Actor, clientID uuid.UUID, req users.CreateRequest) error {
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account.users WHERE lower(email) = lower($1))`, req.Email).Scan(&exists); err != nil {
		return err
	}
	if exists {
		fmt.Println("  sudah ada:", req.Email)
		return nil
	}
	req.PasswordPermanent = true // data contoh dev: kata sandi tetap, tanpa wajib ganti saat login pertama
	out, err := svc.Create(ctx, by, clientID, req)
	if err != nil {
		return fmt.Errorf("buat %s: %w", req.Email, err)
	}
	fmt.Println("  dibuat:", req.Email, "("+out.Username+")")
	return nil
}
