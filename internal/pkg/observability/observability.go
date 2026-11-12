// Package observability memasang Sentry untuk pelacakan error dan panic.
//
// Prinsip: server ini memegang data konsultasi dan identitas pasien, jadi hanya yang perlu untuk mendiagnosis yang dikirim. Tidak ada body request,
// query string, header, cookie, atau IP klien; pengguna dikenali hanya lewat ID akun. Teks yang tetap lolos
// (pesan error, nilai exception) dibersihkan Scrub dari pola data pribadi. Tanpa DSN semuanya nonaktif dan
// tidak berefek apa pun.
package observability

import (
	"context"
	"fmt"
	"time"

	"github.com/getsentry/sentry-go"
)

// Config adalah pengaturan Sentry.
type Config struct {
	// DSN kosong = Sentry nonaktif.
	DSN         string
	Environment string
	// Release mengidentifikasi versi yang berjalan (mis. git SHA); kosong = tidak dikirim.
	Release string
}

// Enabled true bila DSN terisi.
func (c Config) Enabled() bool { return c.DSN != "" }

// Init memasang klien Sentry global. DSN yang formatnya salah dianggap kesalahan konfigurasi (gagal cepat) agar
// salah ketik tidak membuat pemantauan mati diam-diam; Sentry yang tidak terjangkau tidak menggagalkan apa pun.
func Init(cfg Config) error {
	if !cfg.Enabled() {
		return nil
	}
	return initWith(cfg, nil)
}

func initWith(cfg Config, transport sentry.Transport) error {
	opts := sentry.ClientOptions{
		Dsn:              cfg.DSN,
		Environment:      cfg.Environment,
		Release:          cfg.Release,
		AttachStacktrace: true,
		SendDefaultPII:   false,
		// Sentry tidak boleh memperlambat atau menggagalkan layanan: pengiriman asinkron dengan batas waktu flush.
		BeforeSend: BeforeSend,
		// Klien yang memutus koneksi bukan kesalahan server.
		IgnoreErrors: []string{"context canceled"},
		Transport:    transport,
	}
	if err := sentry.Init(opts); err != nil {
		return fmt.Errorf("observability: SENTRY_DSN tidak valid: %w", err)
	}
	return nil
}

// Flush mengirim event yang masih tertahan; panggil sebelum proses berhenti.
func Flush(timeout time.Duration) {
	sentry.Flush(timeout)
}

// WithRequestHub membuat hub terpisah untuk satu request (tag dan pengguna tidak bocor antar-request) dan
// menyimpannya di context.
func WithRequestHub(ctx context.Context, tags map[string]string, transaction string) context.Context {
	hub := sentry.CurrentHub().Clone()
	hub.ConfigureScope(func(s *sentry.Scope) {
		for k, v := range tags {
			if v != "" {
				s.SetTag(k, v)
			}
		}
		if transaction != "" {
			// Nama transaksi = "METHOD /rute/:param" (pola rute, bukan URL berisi ID) agar error mengelompok per endpoint.
			s.AddEventProcessor(func(e *sentry.Event, _ *sentry.EventHint) *sentry.Event {
				e.Transaction = transaction
				return e
			})
		}
	})
	return sentry.SetHubOnContext(ctx, hub)
}

// SetUser mencatat pengguna request ini HANYA lewat ID akun (bukan username, email, atau IP).
func SetUser(ctx context.Context, userID string) {
	if hub := sentry.GetHubFromContext(ctx); hub != nil {
		hub.Scope().SetUser(sentry.User{ID: userID})
	}
}

// Enabled melaporkan apakah Sentry benar-benar terpasang pada proses ini.
func Enabled() bool { return active(sentry.CurrentHub()) }

// RecoverPanic mengirim panic beserta stack-nya; mengembalikan true bila Sentry aktif dan event terkirim.
func RecoverPanic(ctx context.Context, recovered any) bool {
	hub := hubFrom(ctx)
	if !active(hub) {
		return false
	}
	// Selalu sebagai exception (bukan pesan) agar membawa stack tempat panic terjadi dan mengelompok dengan benar.
	err, ok := recovered.(error)
	if !ok {
		err = fmt.Errorf("panic: %v", recovered)
	}
	return hub.RecoverWithContext(ctx, err) != nil
}

// active true bila hub punya klien yang benar-benar terpasang. SDK menyediakan klien nonaktif (tanpa DSN) sebagai
// bawaan, jadi pemeriksaan nil saja tidak cukup.
func active(hub *sentry.Hub) bool {
	c := hub.Client()
	return c != nil && c.Options().Dsn != ""
}

func hubFrom(ctx context.Context) *sentry.Hub {
	if hub := sentry.GetHubFromContext(ctx); hub != nil {
		return hub
	}
	return sentry.CurrentHub()
}
