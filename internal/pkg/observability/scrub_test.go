package observability

import (
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
)

func TestScrub(t *testing.T) {
	tests := map[string]struct{ in, notWant string }{
		"NIK 16 digit":        {"gagal untuk 3201010101010001 di poli", "3201010101010001"},
		"nomor BPJS 13 digit": {"peserta 0001234567890 tidak ditemukan", "0001234567890"},
		"email":               {"kirim ke budi.santoso@rs-harapan.co.id gagal", "budi.santoso@rs-harapan.co.id"},
		"bearer":              {"header Bearer abcdef1234567890xyz ditolak", "abcdef1234567890xyz"},
		"jwt":                 {"token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJl salah", "eyJhbGciOiJIUzI1NiJ9"},
		"password":            {`login gagal password=Rahasia123! untuk user`, "Rahasia123!"},
		"token kv":            {`token: abc123secret`, "abc123secret"},
	}
	for name, tc := range tests {
		got := Scrub(tc.in)
		assert.NotContains(t, got, tc.notWant, name)
		assert.Contains(t, got, redacted, name)
	}

	for _, keep := range []string{"koneksi database putus", "insert encounter gagal (SQLSTATE 23503)", "constraint encounter_session_pair", "antrean 12 penuh", "2026-10-21 sesi 8"} {
		assert.Equal(t, keep, Scrub(keep), "teks biasa tidak diubah")
	}
	assert.Contains(t, Scrub("password=x1"), "password=", "nama kunci dipertahankan, hanya nilainya yang disamarkan")
}

func TestBeforeSendStripsEverythingExceptDiagnostics(t *testing.T) {
	e := &sentry.Event{
		Message:     "gagal untuk 3201010101010001",
		Request:     &sentry.Request{URL: "https://x/api?nik=1", Data: `{"nik":"3201010101010001"}`, Cookies: "sid=1", Headers: map[string]string{"Authorization": "Bearer x"}, QueryString: "nik=1"},
		User:        sentry.User{ID: "u-1", Email: "a@b.id", IPAddress: "10.0.0.1", Username: "budi"},
		Tags:        map[string]string{"log": "pasien 3201010101010001", "route": "/api/v1/x"},
		Exception:   []sentry.Exception{{Type: "*errors.errorString", Value: "NIK 3201010101010001 duplikat"}},
		Breadcrumbs: []*sentry.Breadcrumb{{Message: "query untuk 3201010101010001", Data: map[string]any{"nik": "3201010101010001"}}},
		Contexts:    map[string]sentry.Context{"os": {"name": "linux"}, "runtime": {"name": "go"}, "custom": {"patient": "Budi"}},
		ServerName:  "rs-prod-01",
		Modules:     map[string]string{"x": "1"},
	}

	out := BeforeSend(e, nil)

	assert.Nil(t, out.Request)
	assert.Equal(t, sentry.User{ID: "u-1"}, out.User, "hanya ID akun")
	assert.NotContains(t, out.Message, "3201010101010001")
	assert.NotContains(t, out.Exception[0].Value, "3201010101010001")
	assert.NotContains(t, out.Tags["log"], "3201010101010001")
	assert.Equal(t, "/api/v1/x", out.Tags["route"])
	assert.NotContains(t, out.Breadcrumbs[0].Message, "3201010101010001")
	assert.Nil(t, out.Breadcrumbs[0].Data)
	assert.Contains(t, out.Contexts, "os")
	assert.Contains(t, out.Contexts, "runtime")
	assert.NotContains(t, out.Contexts, "custom", "konteks kustom dibuang")
	assert.Empty(t, out.ServerName)
	assert.Nil(t, out.Modules)

	anon := BeforeSend(&sentry.Event{User: sentry.User{Email: "a@b.id", IPAddress: "1.1.1.1"}}, nil)
	assert.Equal(t, sentry.User{}, anon.User, "tanpa ID: tidak ada data pengguna sama sekali")
}

func TestScrubMedVoiceAPIKey(t *testing.T) {
	got := Scrub("kunci mvk_AbCdEf0123456789-_xyz ditolak")
	if strings.Contains(got, "mvk_AbCdEf") || !strings.Contains(got, redacted) {
		t.Fatalf("kunci API tidak tersamarkan: %q", got)
	}
}
