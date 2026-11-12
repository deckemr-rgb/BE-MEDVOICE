// Command admin: perintah operasional langsung ke database (tanpa HTTP). Kunci API hanya ditampilkan SEKALI saat dibuat.
//
//	go run ./cmd/admin create-client <nama> [-adapter mock] [-origin URL]... [-rate 60] [-quota N]
//	go run ./cmd/admin create-key <client>
//	go run ./cmd/admin create-user <client> <display_name> [-email X] [-nip Y] [-role dokter|admin] [-simrs-id ID]   (kata sandi dari env ADMIN_PASSWORD atau dibuat acak)
//	go run ./cmd/admin create-superadmin <display_name> [-email X] [-nip Y]
//	go run ./cmd/admin webhook-secret <client>
//	go run ./cmd/admin purge
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/database"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "admin:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("perintah: create-client | create-key | create-user | create-superadmin | webhook-secret | purge")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := database.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	keys, err := apikey.New(cfg.Auth.APIKeyPepper)
	if err != nil {
		return err
	}
	auditRepo := audit.NewRepository(pool)
	usersSvc := users.NewService(users.NewRepository(pool), auditRepo, nil)
	system := auditlog.Actor{Type: auditlog.ActorSystem}

	clientID := func(name string) (uuid.UUID, error) {
		var id uuid.UUID
		err := pool.QueryRow(ctx, `SELECT id FROM tenant.client WHERE name = $1`, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, fmt.Errorf("client %q tidak ditemukan", name)
		}
		return id, err
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "create-client":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		var origins multiFlag
		adapter := fs.String("adapter", "internal", "adapter SIMRS")
		rate := fs.Int("rate", 60, "batas request per menit")
		quota := fs.Int("quota", 0, "kuota sesi per bulan (0 = tanpa kuota)")
		fs.Var(&origins, "origin", "origin yang diizinkan (boleh diulang)")
		if err := parse(fs, rest, 1); err != nil {
			return err
		}
		var q *int
		if *quota > 0 {
			q = quota
		}
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO tenant.client (name, allowed_origins, rate_limit_per_min, monthly_quota, simrs_adapter) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			fs.Arg(0), []string(origins), *rate, q, *adapter).Scan(&id); err != nil {
			return err
		}
		e := system.Entry("admin.create_client")
		e.ClientID, e.Entity, e.EntityID = id, "client", id.String()
		if err := auditRepo.Record(ctx, pool, e); err != nil {
			return err
		}
		fmt.Println("client dibuat:", id)

	case "create-key":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		label := fs.String("label", "cli", "label kunci")
		if err := parse(fs, rest, 1); err != nil {
			return err
		}
		cid, err := clientID(fs.Arg(0))
		if err != nil {
			return err
		}
		raw, prefix, hash, err := keys.Generate()
		if err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `INSERT INTO tenant.api_key (client_id, key_prefix, key_hash, label) VALUES ($1, $2, $3, $4)`, cid, prefix, hash, *label); err != nil {
			return err
		}
		e := system.Entry("admin.key_created")
		e.ClientID, e.Entity, e.EntityID, e.After = cid, "api_key", prefix, map[string]any{"prefix": prefix}
		if err := auditRepo.Record(ctx, pool, e); err != nil {
			return err
		}
		fmt.Println("API KEY (simpan sekarang, tidak bisa ditampilkan lagi):", raw)

	case "create-user", "create-superadmin":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		email := fs.String("email", "", "email login (unik)")
		nip := fs.String("nip", "", "NIP login (unik)")
		role := fs.String("role", "", "peran (dokter|admin); superadmin otomatis")
		simrsID := fs.String("simrs-id", "", "kode dokter di SIMRS")
		title := fs.String("title", "", "jabatan (teks bebas)")
		nargs := 2
		if cmd == "create-superadmin" {
			nargs = 1
		}
		if err := parse(fs, rest, nargs); err != nil {
			return err
		}
		var cid uuid.UUID
		var display string
		if cmd == "create-superadmin" {
			if err := pool.QueryRow(ctx, `SELECT id FROM tenant.client WHERE is_platform`).Scan(&cid); err != nil {
				return fmt.Errorf("client platform tidak ada: jalankan migrasi dulu (%w)", err)
			}
			display, *role = fs.Arg(0), "superadmin"
		} else {
			cid, err = clientID(fs.Arg(0))
			if err != nil {
				return err
			}
			display = fs.Arg(1)
		}
		out, err := usersSvc.Create(ctx, system, cid, users.CreateRequest{DisplayName: display, Email: *email, NIP: *nip, Role: *role,
			SimrsUserID: *simrsID, Title: *title, Password: os.Getenv("ADMIN_PASSWORD")})
		if err != nil {
			return err
		}
		fmt.Println("pengguna dibuat:", out.ID, "username:", out.Username)
		if out.TemporaryPassword != "" {
			fmt.Println("kata sandi sementara (tampil sekali):", out.TemporaryPassword)
		}

	case "webhook-secret":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		if err := parse(fs, rest, 1); err != nil {
			return err
		}
		cid, err := clientID(fs.Arg(0))
		if err != nil {
			return err
		}
		fmt.Println("Rahasia webhook (HMAC-SHA256 atas timestamp.body):", keys.WebhookSecret(cid))

	case "purge":
		repo := consult.NewRepository(pool, auditRepo)
		n, err := repo.PurgeExpired(ctx, uuid.Nil)
		if err != nil {
			return err
		}
		fmt.Println("transkrip dihapus:", n)

	default:
		return fmt.Errorf("perintah tidak dikenal: %s", cmd)
	}
	return nil
}

func parse(fs *flag.FlagSet, args []string, nargs int) error {
	// Flag boleh sebelum atau sesudah argumen posisi.
	var pos, flags []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			if i+1 < len(args) && !strings.Contains(args[i], "=") && !strings.HasPrefix(args[i+1], "-") {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, args[i])
	}
	if err := fs.Parse(flags); err != nil {
		return err
	}
	if len(pos) < nargs {
		return fmt.Errorf("butuh %d argumen", nargs)
	}
	return fs.Parse(append(pos, fs.Args()...))
}
