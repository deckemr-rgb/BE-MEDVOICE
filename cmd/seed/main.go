// Command seed mengisi data CONTOH (fiktif) untuk pengembangan: beberapa rumah sakit, superadmin, admin, dokter, role
// buatan rumah sakit (perawat, pendaftaran, admin IT, auditor, kepegawaian) beserta akunnya, unit, antrean hari ini, dan
// beberapa sesi konsultasi contoh (lihat sessions.go) supaya review/riwayat bisa dicoba tanpa ai-backend. Semuanya ditulis ke database lewat service yang sama dengan API (tidak ada data di kode server).
// HANYA untuk dev/data simulasi. Nama, email (.example), dan NIP di bawah ini rekaan, bukan orang sungguhan.
// Kata sandi di bawah ini terkenal (ada di repo): JANGAN dipakai di server sungguhan. Aman dijalankan berulang
// (akun yang sudah ada dilewati; kata sandinya tidak diubah).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/features/visits"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

const (
	passSuperadmin = "SuperAdmin-2026"
	passAdmin      = "AdminRS-2026"
	passDoctor     = "Dokter-2026"
	passStaff      = "StafRS-2026"
)

// staff: akun dengan role buatan rumah sakit; role diisi kode role (name) dari sampleRoles.
type staff struct {
	role string
	user users.CreateRequest
}

type hospital struct {
	name   string
	admin  users.CreateRequest
	doctor []users.CreateRequest
	staff  []staff
}

// Role contoh yang dibuat di setiap rumah sakit. Role bawaan (dokter, admin) sudah ada dari migrasi; ini menunjukkan
// pembagian tugas yang umum: setiap menu dijaga satu izin, jadi tiap role hanya melihat menu miliknya.
var sampleRoles = []users.RoleRequest{
	{Name: "perawat", Label: "Perawat", Description: "Mendampingi dokter: melihat antrean, merekam konsultasi, dan merapikan draf SOAP. Tidak bisa menyetujui atau mengirim SOAP.",
		Permissions: []string{"queue:view", "session:record", "session:read", "soap:edit"}},
	{Name: "pendaftaran", Label: "Petugas Pendaftaran", Description: "Mengelola antrean kunjungan pasien dan daftar unit/poli.",
		Permissions: []string{"visit:manage"}},
	{Name: "admin_it", Label: "Admin IT", Description: "Mengelola integrasi SIMRS (kunci API, webhook), pengaturan rumah sakit, dan membaca log audit. Tanpa akses data klinis.",
		Permissions: []string{"integration:manage", "settings:manage", "audit:read"}},
	{Name: "auditor", Label: "Auditor Mutu", Description: "Hanya membaca log audit rumah sakit.",
		Permissions: []string{"audit:read"}},
	{Name: "kepegawaian", Label: "Kepegawaian", Description: "Mengelola akun pengguna: menambah, menonaktifkan, mengatur role, dan mereset kata sandi.",
		Permissions: []string{"user:manage"}},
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
			{DisplayName: "dr. Fajar Nugroho, Sp.A", Email: "fajar@rs-saya.example", NIP: "198811052015031008", SimrsUserID: "D-0003", Title: "Sp.A"},
		},
		[]staff{
			{"perawat", users.CreateRequest{DisplayName: "Ns. Rina Wulandari", Email: "rina@rs-saya.example", NIP: "199204122017032009", Title: "Perawat Poli Umum"}},
			{"perawat", users.CreateRequest{DisplayName: "Ns. Agus Setiawan", Email: "agus@rs-saya.example", NIP: "199006302016011010", Title: "Perawat Poli Penyakit Dalam"}},
			{"pendaftaran", users.CreateRequest{DisplayName: "Dimas Saputra", Email: "dimas@rs-saya.example", NIP: "199508172019011011", Title: "Petugas Pendaftaran"}},
			{"admin_it", users.CreateRequest{DisplayName: "Yoga Permana", Email: "yoga@rs-saya.example", NIP: "199103212015011012", Title: "Staf IT"}},
			{"auditor", users.CreateRequest{DisplayName: "Lina Marlina", Email: "lina@rs-saya.example", NIP: "198409092009012013", Title: "Komite Mutu"}},
			{"kepegawaian", users.CreateRequest{DisplayName: "Tari Handayani", Email: "tari@rs-saya.example", NIP: "198712242011012014", Title: "Staf Kepegawaian"}},
		}},
	{"rs-medika-jakarta",
		users.CreateRequest{DisplayName: "Admin Medika", Email: "admin@medika-jakarta.example", NIP: "198202022011012004", Title: "Admin SIMRS"},
		[]users.CreateRequest{{DisplayName: "dr. Andi Pratama", Email: "andi@medika-jakarta.example", NIP: "199001012018011005", SimrsUserID: "D-0001", Title: "Dokter Umum"}},
		[]staff{{"perawat", users.CreateRequest{DisplayName: "Ns. Putri Anggraini", Email: "putri@medika-jakarta.example", NIP: "199305152018032015", Title: "Perawat"}}}},
	{"rs-harapan-bandung",
		users.CreateRequest{DisplayName: "Admin Harapan", Email: "admin@harapan-bandung.example", NIP: "198303032012012006", Title: "Admin SIMRS"},
		[]users.CreateRequest{{DisplayName: "dr. Maya Kusuma", Email: "maya@harapan-bandung.example", NIP: "199102022019012007", SimrsUserID: "D-0001", Title: "Dokter Umum"}},
		[]staff{{"perawat", users.CreateRequest{DisplayName: "Ns. Bayu Firmansyah", Email: "bayu@harapan-bandung.example", NIP: "199407072019031016", Title: "Perawat"}}}},
	{"rs-sehat-surabaya",
		users.CreateRequest{DisplayName: "Admin Sehat Surabaya", Email: "admin@sehat-surabaya.example", NIP: "198104042010011017", Title: "Admin SIMRS"},
		[]users.CreateRequest{
			{DisplayName: "dr. Rizky Ramadhan", Email: "rizky@sehat-surabaya.example", NIP: "198909092016011018", SimrsUserID: "D-0001", Title: "Dokter Umum"},
			{DisplayName: "dr. Nadia Putri, Sp.OG", Email: "nadia@sehat-surabaya.example", NIP: "198612122013032019", SimrsUserID: "D-0002", Title: "Sp.OG"},
		},
		[]staff{
			{"perawat", users.CreateRequest{DisplayName: "Ns. Wahyu Hidayat", Email: "wahyu@sehat-surabaya.example", NIP: "199301012018011020", Title: "Perawat"}},
			{"pendaftaran", users.CreateRequest{DisplayName: "Sinta Maharani", Email: "sinta@sehat-surabaya.example", NIP: "199602022020012021", Title: "Petugas Pendaftaran"}},
		}},
	{"rs-bunda-yogyakarta",
		users.CreateRequest{DisplayName: "Admin Bunda Yogyakarta", Email: "admin@bunda-yogyakarta.example", NIP: "198505052011012022", Title: "Admin SIMRS"},
		[]users.CreateRequest{
			{DisplayName: "dr. Laras Pramesti, Sp.A", Email: "laras@bunda-yogyakarta.example", NIP: "198703032014032023", SimrsUserID: "D-0001", Title: "Sp.A"},
			{DisplayName: "dr. Bagus Wicaksono", Email: "bagus@bunda-yogyakarta.example", NIP: "199204042019011024", SimrsUserID: "D-0002", Title: "Dokter Umum"},
		},
		[]staff{
			{"perawat", users.CreateRequest{DisplayName: "Ns. Ayu Kartika", Email: "ayu@bunda-yogyakarta.example", NIP: "199505052020032025", Title: "Perawat"}},
			{"admin_it", users.CreateRequest{DisplayName: "Eko Prasetyo", Email: "eko@bunda-yogyakarta.example", NIP: "199006062015011026", Title: "Staf IT"}},
		}},
	{"rs-mitra-medan",
		users.CreateRequest{DisplayName: "Admin Mitra Medan", Email: "admin@mitra-medan.example", NIP: "198307072010011027", Title: "Admin SIMRS"},
		[]users.CreateRequest{{DisplayName: "dr. Togar Simanjuntak, Sp.PD", Email: "togar@mitra-medan.example", NIP: "198408082012011028", SimrsUserID: "D-0001", Title: "Sp.PD"}},
		[]staff{{"perawat", users.CreateRequest{DisplayName: "Ns. Melati Siregar", Email: "melati@mitra-medan.example", NIP: "199409092019032029", Title: "Perawat"}}}},
	{"klinik-pratama-makassar",
		users.CreateRequest{DisplayName: "Admin Klinik Pratama", Email: "admin@pratama-makassar.example", NIP: "198810102014011030", Title: "Admin Klinik"},
		[]users.CreateRequest{{DisplayName: "dr. Andi Tenri", Email: "tenri@pratama-makassar.example", NIP: "199111112018032031", SimrsUserID: "D-0001", Title: "Dokter Umum"}},
		nil},
}

func main() {
	demo := flag.Bool("demo", false, "isi fixture rumah sakit demo rs-saya")
	flag.Parse()
	if err := run(*demo); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run(demo bool) error {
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
	consultRepo := consult.NewRepository(pool, auditRepo)

	var platformID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM tenant.client WHERE is_platform`).Scan(&platformID); err != nil {
		return fmt.Errorf("client platform tidak ada: jalankan migrasi dulu (%w)", err)
	}
	if err := ensureUser(ctx, pool, usersSvc, by, platformID, users.CreateRequest{DisplayName: "Super Admin MedVoice", Email: "superadmin@medvoice.example",
		Role: "superadmin", Title: "Pengelola Platform", Password: passSuperadmin}); err != nil {
		return err
	}
	for _, h := range hospitals {
		if demo && h.name != "rs-saya" {
			continue
		}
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
		codes, err := ensureRoles(ctx, usersSvc, by, cid)
		if err != nil {
			return fmt.Errorf("role %s: %w", h.name, err)
		}
		for _, st := range h.staff {
			u := st.user
			u.Role, u.Password = codes[st.role], passStaff
			if err := ensureUser(ctx, pool, usersSvc, by, cid, u); err != nil {
				return err
			}
		}
		if err := seedQueue(ctx, visitsSvc, cid, h, time.Now().In(loc)); err != nil {
			return err
		}
		if err := seedSessions(ctx, pool, consultRepo, cid, h, time.Now().In(loc)); err != nil {
			return err
		}
		if demo {
			if err := seedDengueCodes(ctx, pool, consultRepo, cid); err != nil {
				return err
			}
		}
	}
	if demo {
		fmt.Println("Seed demo rs-saya selesai.")
		return nil
	}
	fmt.Println("seed selesai. Login (email + kata sandi):")
	fmt.Printf("  superadmin@medvoice.example / %s\n", passSuperadmin)
	fmt.Printf("  admin@rs-saya.example / %s\n", passAdmin)
	fmt.Printf("  budi@rs-saya.example / %s  (semua dokter)\n", passDoctor)
	fmt.Printf("  rina@rs-saya.example (perawat), dimas@ (pendaftaran), yoga@ (admin IT), lina@ (auditor), tari@ (kepegawaian) / %s\n", passStaff)
	return nil
}

// ensureRoles membuat role contoh yang belum ada di rumah sakit ini dan mengembalikan peta kode role (name) -> kunci
// internal (code) untuk dipasang pada pengguna. Role yang sudah ada dibiarkan (izinnya tidak ditimpa).
func ensureRoles(ctx context.Context, svc users.Service, by auditlog.Actor, clientID uuid.UUID) (map[string]string, error) {
	existing, _, err := svc.ListRoles(ctx, clientID)
	if err != nil {
		return nil, err
	}
	codes := map[string]string{}
	for _, r := range existing {
		codes[r.Name] = r.Code
	}
	for _, req := range sampleRoles {
		if _, ok := codes[req.Name]; ok {
			continue
		}
		r, err := svc.CreateRole(ctx, by, clientID, req)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", req.Name, err)
		}
		codes[r.Name] = r.Code
	}
	return codes, nil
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
