// Command seed mengisi data CONTOH (fiktif) untuk pengembangan: beberapa rumah sakit, superadmin, admin, dokter, unit,
// dan antrean kunjungan hari ini. Semuanya ditulis ke database lewat service yang sama dengan API (tidak ada data di kode server).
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
	"medvoice-server/internal/features/visits"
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

// Pasien contoh (fiktif) untuk antrean hari ini; dibagi bergiliran ke dokter tiap rumah sakit.
var samplePatients = []struct{ name, rm, sex, birth, complaint, state string }{
	{"Budi Santoso", "00-12-45-88", "L", "1974-03-02", "Kontrol hipertensi", "menunggu"},
	{"Siti Rahmawati", "00-13-02-17", "P", "1981-07-19", "Sakit kepala 5 hari", "menunggu"},
	{"Andi Pratama", "00-09-77-31", "L", "1997-01-25", "Demam & batuk 3 hari", "menunggu"},
	{"Dewi Lestari", "00-14-20-05", "P", "1992-09-08", "Nyeri ulu hati", "menunggu"},
	{"Rudi Hartono", "00-11-63-90", "L", "1965-05-30", "Kontrol DM tipe 2", "menunggu"},
	{"Maya Kusuma", "00-15-08-42", "P", "2018-02-14", "Ruam kulit", "belum_hadir"},
	{"Hendra Wijaya", "00-10-34-56", "L", "1986-11-03", "Nyeri pinggang", "menunggu"},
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
	auditRepo := audit.NewRepository(pool)
	usersSvc := users.NewService(users.NewRepository(pool), auditRepo, nil)
	by := auditlog.Actor{Type: auditlog.ActorSystem}
	tz := os.Getenv("TIMEZONE")
	if tz == "" {
		tz = "Asia/Jakarta"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("TIMEZONE tidak valid: %w", err)
	}
	visitsSvc := visits.NewService(visits.NewRepository(pool, auditRepo), loc, 0)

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
		if err := seedQueue(ctx, visitsSvc, cid, h, time.Now().In(loc)); err != nil {
			return err
		}
	}
	fmt.Println("seed selesai. Login (email + kata sandi):")
	fmt.Printf("  superadmin@medvoice.example / %s\n", passSuperadmin)
	fmt.Printf("  admin@rs-saya.example / %s\n", passAdmin)
	fmt.Printf("  budi@rs-saya.example / %s\n", passDoctor)
	return nil
}

// seedQueue mengisi antrean hari ini lewat jalur yang sama dengan sinkronisasi SIMRS (disimpan menurut no_rawat, jadi
// aman diulang). Unit "Poli Umum" dibuat bila belum ada.
func seedQueue(ctx context.Context, svc visits.Service, clientID uuid.UUID, h hospital, today time.Time) error {
	if len(h.doctor) == 0 {
		return nil
	}
	date := today.Format("2006-01-02")
	items := make([]visits.SyncItem, len(samplePatients))
	for i, p := range samplePatients {
		d := h.doctor[i%len(h.doctor)]
		items[i] = visits.SyncItem{NoRawat: fmt.Sprintf("%s/%04d", today.Format("2006/01/02"), i+1), Unit: "Poli Umum", DoctorSimrsID: d.SimrsUserID,
			VisitDate: date, VisitTime: fmt.Sprintf("%02d:%02d", 8+i/3, (i%3)*20), PatientName: p.name, PatientRM: p.rm, Sex: p.sex,
			BirthDate: p.birth, Complaint: p.complaint, State: p.state}
	}
	out, err := svc.Sync(ctx, auditlog.System(clientID), visits.SyncRequest{Items: items})
	if err != nil {
		return fmt.Errorf("antrean %s: %w", h.name, err)
	}
	if len(out.Errors) > 0 {
		return fmt.Errorf("antrean %s: %d kunjungan ditolak (%s)", h.name, len(out.Errors), out.Errors[0].Code)
	}
	fmt.Println("  antrean", h.name+":", out.Saved, "kunjungan hari ini")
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
