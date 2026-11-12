package observability

import (
	"context"
	"errors"
	"log/slog"

	"github.com/getsentry/sentry-go"
)

// AttrSkip menandai catatan log yang sudah dikirim ke Sentry lewat jalur lain (mis. panic) agar tidak terkirim dua kali.
const AttrSkip = "sentry_skip"

// tagKeys adalah satu-satunya atribut log yang ikut ke Sentry (sebagai tag). Atribut lain dibuang karena tidak ada
// jaminan isinya bebas data pasien. Tambahkan kunci baru di sini hanya bila nilainya pasti bukan data pribadi.
var tagKeys = map[string]bool{"request_id": true, "code": true, "route": true, "method": true, "status": true, "component": true,
	"session_id": true, "job_id": true, "kind": true}

// NewSlogHandler membungkus handler slog: setiap catatan berlevel Error ke atas juga dikirim ke Sentry, tanpa
// mengubah satu pun pemanggil log. Atribut "error" (bila bertipe error) menjadi exception; pesan dan atribut
// lain hanya ikut bila ada di tagKeys. Context request (hub per request) dipakai bila ada.
func NewSlogHandler(next slog.Handler) slog.Handler { return &slogHandler{next: next} }

type slogHandler struct {
	next    slog.Handler
	attrs   []slog.Attr
	grouped bool // atribut di dalam grup tidak pernah jadi tag
}

func (h *slogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.next.Handle(ctx, r)
	if r.Level >= slog.LevelError {
		h.capture(ctx, r)
	}
	return err
}

func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := &slogHandler{next: h.next.WithAttrs(attrs), grouped: h.grouped}
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	if h.grouped {
		c.attrs = h.attrs // atribut dalam grup diabaikan
	}
	return c
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	return &slogHandler{next: h.next.WithGroup(name), attrs: h.attrs, grouped: true}
}

func (h *slogHandler) capture(ctx context.Context, r slog.Record) {
	hub := hubFrom(ctx)
	if !active(hub) {
		return // Sentry nonaktif
	}

	tags := map[string]string{}
	var cause error
	skip := false
	visit := func(a slog.Attr) bool {
		switch {
		case a.Key == AttrSkip:
			skip = true
		case a.Key == "error":
			if e, ok := a.Value.Any().(error); ok {
				cause = e
			}
		case tagKeys[a.Key] && !h.grouped:
			tags[a.Key] = a.Value.String()
		}
		return true
	}
	for _, a := range h.attrs {
		visit(a)
	}
	r.Attrs(visit)
	if skip || (cause != nil && errors.Is(cause, context.Canceled)) {
		return
	}

	hub.WithScope(func(scope *sentry.Scope) {
		scope.SetLevel(sentry.LevelError)
		for k, v := range tags {
			scope.SetTag(k, v)
		}
		scope.SetTag("log", r.Message)
		// Kelompokkan berdasarkan pesan log + kode, bukan stack: satu masalah, satu isu, di mana pun dipanggil.
		fingerprint := []string{r.Message}
		if code := tags["code"]; code != "" {
			fingerprint = append(fingerprint, code)
		}
		scope.SetFingerprint(fingerprint)
		if cause != nil {
			hub.CaptureException(cause)
			return
		}
		hub.CaptureMessage(r.Message)
	})
}
