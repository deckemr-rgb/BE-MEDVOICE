package observability

import (
	"regexp"

	"github.com/getsentry/sentry-go"
)

const redacted = "[REDACTED]"

// Pola data pribadi yang sering terselip di pesan error. Dasarnya kehati-hatian: lebih baik terlalu banyak yang
// disamarkan daripada satu NIK bocor ke layanan pihak ketiga.
var scrubPatterns = []*regexp.Regexp{
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`),            // JWT
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{8,}`),                                   // header Authorization
	regexp.MustCompile(`mvk_[A-Za-z0-9_-]{8,}`),                                                 // kunci API MedVoice
	regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),                        // email
	regexp.MustCompile(`\b\d{13,}\b`),                                                           // NIK (16), nomor BPJS (13), kartu, telepon panjang
	regexp.MustCompile(`(?i)(password|passwd|secret|token|authorization)(["'\s:=]+)[^\s"',;]+`), // pasangan kunci-nilai rahasia
}

// Scrub menyamarkan pola data pribadi dan rahasia pada teks.
func Scrub(s string) string {
	for i, re := range scrubPatterns {
		if i == len(scrubPatterns)-1 {
			s = re.ReplaceAllString(s, "${1}${2}"+redacted)
			continue
		}
		s = re.ReplaceAllString(s, redacted)
	}
	return s
}

// BeforeSend membersihkan setiap event sebelum meninggalkan server. Dipasang sebagai ClientOptions.BeforeSend,
// sehingga berlaku untuk semua jalur pengiriman (panic, slog, maupun pemanggilan langsung).
func BeforeSend(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
	// Tidak pernah mengirim data request: body, query string, cookie, header, dan alamat IP.
	event.Request = nil
	event.Modules = nil
	// Konteks hanya yang menjelaskan lingkungan proses; sisanya (mis. data kustom) dibuang.
	for k := range event.Contexts {
		if k != "os" && k != "runtime" {
			delete(event.Contexts, k)
		}
	}
	if event.User.ID != "" {
		event.User = sentry.User{ID: event.User.ID}
	} else {
		event.User = sentry.User{}
	}
	event.ServerName = ""

	event.Message = Scrub(event.Message)
	for i := range event.Exception {
		event.Exception[i].Value = Scrub(event.Exception[i].Value)
	}
	for i := range event.Breadcrumbs {
		event.Breadcrumbs[i].Message = Scrub(event.Breadcrumbs[i].Message)
		event.Breadcrumbs[i].Data = nil
	}
	for k, v := range event.Tags {
		event.Tags[k] = Scrub(v)
	}
	return event
}
