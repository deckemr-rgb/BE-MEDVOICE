package audit

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/auditlog"
)

// Label aksi untuk halaman admin (kode aksi adalah kontrak dengan frontend; label hanya tampilan).
var actionLabel = map[string]string{
	"auth.login": "Masuk", "auth.login_failed": "Gagal masuk (kata sandi/akun salah)", "user.password_changed": "Ganti kata sandi sendiri",
	"session.create": "Mulai sesi konsultasi", "session.finish": "Selesai merekam", "audio.upload": "Unggah audio",
	"audio.deleted": "Audio dihapus", "audio.kept_dev": "Audio ditahan (mode uji)", "soap.ai_generated": "Draf SOAP dibuat AI",
	"soap.edit": "SOAP diedit dokter", "soap.approve": "SOAP disetujui dokter", "review.view": "Membuka review SOAP",
	"code.set": "Kode diubah dokter", "transcript.purged": "Transkrip dihapus (retensi)", "simrs.submit": "Kirim SOAP ke SIMRS",
	"simrs.resubmit": "Kirim ulang SOAP ke SIMRS", "webhook.sent": "Webhook terkirim", "webhook.failed": "Webhook gagal",
	"widget.token_issued": "Token widget diterbitkan",
	"admin.user_created":  "Pengguna dibuat", "admin.user_updated": "Pengguna diubah", "admin.password_reset": "Kata sandi pengguna diatur ulang",
	"admin.key_created": "Kunci API dibuat", "admin.key_revoked": "Kunci API dicabut", "admin.webhook_set": "Webhook diubah",
	"admin.webhook_secret_viewed": "Rahasia webhook dilihat", "admin.adapter_set": "Adapter SIMRS diganti", "admin.origins_set": "Origin diubah",
	"admin.privacy_set": "Pengaturan data & privasi diubah", "admin.security_set": "Pengaturan keamanan diubah", "admin.purge_run": "Pembersihan transkrip dijalankan",
	"admin.audit_exported":      "Log audit diekspor",
	"platform.hospital_created": "Rumah sakit dibuat", "platform.hospital_updated": "Rumah sakit diubah",
}

var detailKey = map[string]string{
	"retention_days": "masa simpan (hari)", "consent_custom": "teks persetujuan kustom", "transcripts_recalculated": "transkrip dihitung ulang",
	"session_minutes": "masa sesi (menit)", "ok": "berhasil", "error_code": "kode galat", "error": "galat", "event": "event", "attempt": "percobaan ke",
	"role": "peran", "active": "aktif", "rows": "jumlah baris", "transcripts_purged": "transkrip dihapus", "name": "nama", "adapter": "adapter",
	"count": "jumlah", "configured": "terisi", "scheme": "skema", "prefix": "awalan", "version": "versi", "sentences": "kalimat",
	"channels": "kanal", "files": "berkas", "flagged_acknowledged": "kalimat bertanda diakui",
}

var detailField = map[string]string{"display_name": "nama", "email": "email", "nip": "NIP", "simrs_user_id": "ID SIMRS", "role": "peran", "active": "status aktif", "title": "jabatan"}

var actorKind = map[string]string{auditlog.ActorUser: "pengguna", auditlog.ActorAPIClient: "kunci API", auditlog.ActorSystem: "otomatis", auditlog.ActorAI: "AI"}

type service struct {
	repo Repository
}

func NewService(repo Repository) Service {
	return &service{repo: repo}
}

func (s *service) BySession(ctx context.Context, sc SessionScope) ([]SessionEntryResponse, error) {
	rows, err := s.repo.ListBySession(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := make([]SessionEntryResponse, len(rows))
	for i, r := range rows {
		out[i] = SessionEntryResponse{At: r.At, ActorType: r.ActorType, ActorID: r.ActorID, Action: r.Action, Entity: r.Entity, EntityID: r.EntityID, After: r.After}
	}
	return out, nil
}

func (s *service) List(ctx context.Context, q Query) (int64, []ItemResponse, error) {
	q.Limit = clamp(q.Limit, 1, 200, 50)
	q.Offset = max(q.Offset, 0)
	total, rows, err := s.repo.List(ctx, q)
	if err != nil {
		return 0, nil, err
	}
	out := make([]ItemResponse, len(rows))
	for i, r := range rows {
		out[i] = toItem(r)
	}
	return total, out, nil
}

// CSV mengekspor sampai 5000 baris; ekspor sendiri dicatat sebagai tindakan admin.
func (s *service) CSV(ctx context.Context, q Query, by auditlog.Actor) ([]byte, int, error) {
	q.Limit, q.Offset = 5000, 0
	_, rows, err := s.repo.List(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	var buf bytes.Buffer
	buf.WriteString("\uFEFF") // BOM agar Excel membaca UTF-8
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"Waktu", "Pelaku", "Jenis pelaku", "Aksi", "Kode aksi", "Keterangan", "Objek", "IP"})
	for _, r := range rows {
		it := toItem(r)
		_ = w.Write([]string{csvSafe(it.At.Format("2006-01-02T15:04:05Z07:00")), csvSafe(it.Actor), csvSafe(it.ActorType), csvSafe(it.Label),
			csvSafe(it.Action), csvSafe(it.Detail), csvSafe(it.Entity), csvSafe(it.IP)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, 0, fmt.Errorf("audit: csv: %w", err)
	}
	e := by.Entry("admin.audit_exported")
	e.After = map[string]any{"rows": len(rows)}
	if err := s.repo.Record(ctx, nil, e); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), len(rows), nil
}

func (s *service) WebhookLog(ctx context.Context, clientID uuid.UUID, limit int) ([]WebhookLogItem, error) {
	rows, err := s.repo.WebhookLog(ctx, clientID, clamp(limit, 1, 100, 30))
	if err != nil {
		return nil, err
	}
	out := make([]WebhookLogItem, len(rows))
	for i, r := range rows {
		it := WebhookLogItem{At: r.At, OK: r.Action == "webhook.sent", Attempt: r.After["attempt"]}
		if r.SessionID != uuid.Nil {
			sid := r.SessionID
			it.SessionID = &sid
		}
		it.Event, _ = r.After["event"].(string)
		if e, ok := r.After["error"].(string); ok {
			it.Error = e
		} else if e, ok := r.After["error_code"].(string); ok {
			it.Error = e
		}
		out[i] = it
	}
	return out, nil
}

func toItem(r Row) ItemResponse {
	var parts []string
	if f, ok := r.After["fields"].([]any); ok && len(f) > 0 {
		names := make([]string, 0, len(f))
		for _, x := range f {
			s, _ := x.(string)
			if l, ok := detailField[s]; ok {
				s = l
			}
			names = append(names, s)
		}
		parts = append(parts, "diubah: "+strings.Join(names, ", "))
	}
	keys := make([]string, 0, len(r.After))
	for k, v := range r.After {
		if v == nil || k == "fields" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		label := k
		if l, ok := detailKey[k]; ok {
			label = l
		}
		parts = append(parts, label+": "+fmtValue(r.After[k]))
	}
	actor := r.ActorName
	if r.ActorType == auditlog.ActorSystem {
		actor = "Sistem"
	} else if actor == "" {
		actor = r.ActorID
		if actor == "" {
			actor = r.ActorType
		}
	}
	kind := r.ActorType
	if k, ok := actorKind[kind]; ok {
		kind = k
	}
	label := r.Action
	if l, ok := actionLabel[r.Action]; ok {
		label = l
	}
	detail := strings.Join(parts, "; ")
	if len(detail) > 200 {
		detail = detail[:200]
	}
	it := ItemResponse{ID: r.ID, At: r.At, ActorType: kind, Actor: actor, Action: r.Action, Label: label, Entity: r.Entity, IP: r.IP, Detail: detail}
	if r.SessionID != uuid.Nil {
		sid := r.SessionID
		it.SessionID = &sid
	}
	return it
}

func fmtValue(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "ya"
		}
		return "tidak"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	default:
		return fmt.Sprint(v)
	}
}

// csvSafe mencegah injeksi rumus saat CSV dibuka di Excel.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func clamp(v, lo, hi, def int) int {
	if v == 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
