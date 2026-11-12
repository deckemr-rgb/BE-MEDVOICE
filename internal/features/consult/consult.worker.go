package consult

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/webhook"
)

// Worker menjalankan pekerjaan latar di dalam proses server: pipeline sesi (antrean di tabel consult.job, diklaim
// dengan SKIP LOCKED sehingga beberapa instance aman), pengiriman webhook (outbox dengan percobaan ulang), dan
// penyapuan retensi transkrip + sisa folder audio basi.
type Worker struct {
	repo     Repository
	pipeline *Pipeline
	sender   *webhook.Sender
	keys     *apikey.Hasher
	log      *slog.Logger
	cfg      WorkerConfig
}

type WorkerConfig struct {
	Concurrency   int
	PollInterval  time.Duration
	WebhookEvery  time.Duration // default 5s
	PurgeEvery    time.Duration // default 1h
	AudioDir      string
	MaxWebhookTry int // default 5
	// ExtraPurge: pembersihan berkala milik fitur lain (mis. data kunjungan lewat retensi), dijalankan bersama purge
	// transkrip. Mengembalikan jumlah yang dihapus; dihubungkan di cmd/server/wiring.go.
	ExtraPurge func(ctx context.Context) (int, error)
}

func NewWorker(repo Repository, pipeline *Pipeline, sender *webhook.Sender, keys *apikey.Hasher, log *slog.Logger, cfg WorkerConfig) *Worker {
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.WebhookEvery <= 0 {
		cfg.WebhookEvery = 5 * time.Second
	}
	if cfg.PurgeEvery <= 0 {
		cfg.PurgeEvery = time.Hour
	}
	if cfg.MaxWebhookTry <= 0 {
		cfg.MaxWebhookTry = 5
	}
	if log == nil {
		log = slog.Default()
	}
	return &Worker{repo: repo, pipeline: pipeline, sender: sender, keys: keys, log: log, cfg: cfg}
}

// Start menjalankan goroutine worker; stop menunggu pekerjaan yang sedang berjalan selesai (dibatasi ctx pemanggil).
func (w *Worker) Start(parent context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	for i := 0; i < w.cfg.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.loop(ctx, w.cfg.PollInterval, w.runOnePipeline)
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		w.loop(ctx, w.cfg.WebhookEvery, w.deliverWebhooks)
	}()
	go func() {
		defer wg.Done()
		w.loop(ctx, w.cfg.PurgeEvery, w.purge)
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}

// loop memanggil fn berulang; fn mengembalikan true bila masih ada pekerjaan (langsung ulang tanpa menunggu).
func (w *Worker) loop(ctx context.Context, every time.Duration, fn func(context.Context) bool) {
	for {
		more := w.safe(ctx, fn)
		if !more {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		} else if ctx.Err() != nil {
			return
		}
	}
}

func (w *Worker) safe(ctx context.Context, fn func(context.Context) bool) (more bool) {
	defer func() {
		if r := recover(); r != nil { // panic di satu pekerjaan tidak boleh menjatuhkan server
			w.log.Error("worker: panic", "panic", r)
			more = false
		}
	}()
	return fn(ctx)
}

func (w *Worker) runOnePipeline(ctx context.Context) bool {
	sessionID, clientID, ok, err := w.repo.ClaimNext(ctx)
	if err != nil {
		w.log.Error("worker: klaim job", "error", err)
		return false
	}
	if !ok {
		return false
	}
	// Sesi yang sudah diklaim diselesaikan walau server diminta berhenti (hasilnya tetap konsisten); pemanggil menunggu lewat Start().stop.
	w.pipeline.Run(context.WithoutCancel(ctx), sessionID, clientID)
	return true
}

func (w *Worker) deliverWebhooks(ctx context.Context) bool {
	batch, err := w.repo.ClaimWebhooks(ctx, 20, 2*time.Minute)
	if err != nil {
		w.log.Error("worker: klaim webhook", "error", err)
		return false
	}
	for _, d := range batch {
		w.deliver(ctx, d)
	}
	return len(batch) == 20
}

func (w *Worker) deliver(ctx context.Context, d WebhookDelivery) {
	if d.WebhookURL == "" {
		_ = w.repo.WebhookResult(ctx, d.ID, "failed", "webhook_not_configured", time.Now(), nil)
		return
	}
	attempt := d.Attempts + 1
	ev := webhook.Event{Event: d.Event, SessionID: d.SessionID.String(), Status: d.Status, Jobs: d.Jobs}
	err := w.sender.Send(ctx, d.WebhookURL, w.keys.WebhookSecret(d.ClientID), ev)
	if err == nil {
		e := auditlog.System(d.ClientID).Entry("webhook.sent")
		e.SessionID, e.After = d.SessionID, map[string]any{"event": d.Event, "attempt": attempt}
		if err := w.repo.WebhookResult(ctx, d.ID, "sent", "", time.Now(), &e); err != nil {
			w.log.Error("worker: catat webhook", "error", err)
		}
		return
	}
	e := auditlog.System(d.ClientID).Entry("webhook.failed")
	e.SessionID, e.After = d.SessionID, map[string]any{"event": d.Event, "attempt": attempt, "error": err.Error()}
	state, next := "pending", time.Now().Add(backoff(attempt))
	if attempt >= w.cfg.MaxWebhookTry {
		state = "failed"
	}
	if err := w.repo.WebhookResult(ctx, d.ID, state, err.Error(), next, &e); err != nil {
		w.log.Error("worker: catat webhook", "error", err)
	}
}

// backoff: 10s, 20s, 40s, ... maksimal 10 menit.
func backoff(attempt int) time.Duration {
	d := 10 * time.Second
	for i := 1; i < attempt && d < 10*time.Minute; i++ {
		d *= 2
	}
	return min(d, 10*time.Minute)
}

func (w *Worker) purge(ctx context.Context) bool {
	n, err := w.repo.PurgeExpired(ctx, uuid.Nil)
	if err != nil {
		w.log.Error("worker: purge transkrip", "error", err)
	} else if n > 0 {
		w.log.Info("worker: transkrip lewat retensi dihapus", "count", n)
	}
	if w.cfg.ExtraPurge != nil {
		if n, err := w.cfg.ExtraPurge(ctx); err != nil {
			w.log.Error("worker: purge kunjungan", "error", err)
		} else if n > 0 {
			w.log.Info("worker: kunjungan lewat retensi dihapus", "count", n)
		}
	}
	// Folder audio basi (>24 jam, mis. sesi yang tidak pernah diselesaikan) dibuang agar audio pasien tidak tertinggal.
	entries, err := os.ReadDir(w.cfg.AudioDir)
	if err != nil {
		return false
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "_kept" {
			continue
		}
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(w.cfg.AudioDir, e.Name()))
		}
	}
	return false
}
