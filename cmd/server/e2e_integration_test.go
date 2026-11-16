//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/features/users"
	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/password"
	"medvoice-server/internal/pkg/testutil"
)

// Uji ujung-ke-ujung terhadap PostgreSQL sungguhan dengan ai-backend PALSU (httptest). Butuh TEST_DATABASE_URL ke
// database yang boleh dikosongkan. Alur: superadmin membuat RS + admin -> admin membuat kunci API & dokter -> dokter
// membuka sesi, unggah audio, selesai -> worker memanggil AI palsu -> review -> sunting SOAP -> setujui -> kirim ke SIMRS
// (mock) -> webhook terkirim dan bertanda tangan -> audit tercatat; kunci API membuat sesi dan token widget.

const serviceKey = "ai-service-key-0123456789"

type fakeAI struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string
}

func (f *fakeAI) handler() http.Handler {
	mux := http.NewServeMux()
	wrap := func(name string, fn func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(aiclient.HeaderServiceKey) != serviceKey {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			f.calls = append(f.calls, name)
			f.mu.Unlock()
			fn(w, r)
		}
	}
	js := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /ai/v1/health", wrap("health", func(w http.ResponseWriter, _ *http.Request) {
		js(w, map[string]any{"stt": map[string]any{"reachable": true}, "llm": map[string]any{"reachable": true}, "terminology": []any{}})
	}))
	mux.HandleFunc("POST /ai/v1/transcribe", wrap("transcribe", func(w http.ResponseWriter, r *http.Request) {
		_, hdr, err := r.FormFile("file")
		if err != nil || hdr.Size == 0 {
			http.Error(w, "no file", 400)
			return
		}
		js(w, aiclient.TranscribeResult{Model: "fake-stt", Language: "id", Segments: []aiclient.Segment{
			{StartMs: 0, EndMs: 3000, Text: "Saya demam tiga hari, Dok."}, {StartMs: 3000, EndMs: 6000, Text: "Diagnosisnya hipertensi."}}})
	}))
	mux.HandleFunc("POST /ai/v1/analyze", wrap("analyze", func(w http.ResponseWriter, r *http.Request) {
		var req aiclient.AnalyzeRequest
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
		require.Len(f.t, req.Segments, 4, "dua kanal x dua segmen, berurutan waktu")
		conf := 0.9
		js(w, aiclient.AnalyzeResult{Model: "fake-llm", PromptVersion: "v-test", Attempts: 1,
			Items: []aiclient.Item{
				{Field: "keluhan_utama", Status: "dilaporkan_pasien", Teks: "demam 3 hari", Evidence: "Saya demam tiga hari", SegmentIdxs: []int{0}, StartMs: 0, EndMs: 3000, Verdict: "diterima", Reasons: []string{}},
				{Field: "diagnosis", Status: "dinyatakan_dokter", Teks: "hipertensi", Evidence: "Diagnosisnya hipertensi", SegmentIdxs: []int{1}, StartMs: 3000, EndMs: 6000, Verdict: "ditandai", Reasons: []string{"pembicara_tidak_diketahui_dokter_harus_konfirmasi"}},
			},
			Missed: []aiclient.Missed{{Kind: "angka_satuan", Mention: "3 hari", SegmentIdx: 0, StartMs: 0, EndMs: 3000}},
			Codes: []aiclient.CodeSuggestion{{ItemIndex: 1, System: "ICD10", SystemVersion: "2019", Candidates: []aiclient.Candidate{{Code: "I10", Display: "Essential (primary) hypertension", Sim: 0.9}},
				SuggestedCode: "I10", SuggestedDisplay: "Essential (primary) hypertension", Confidence: &conf, State: "saran", Reason: "butir_ditandai"}},
			SOAP: []aiclient.SOAPSentence{
				{Section: "S", Idx: 0, Text: "Keluhan utama (dilaporkan pasien): demam 3 hari", EvidenceItemIndexes: []int{0}},
				{Section: "O", Idx: 0, Text: "Tidak disebutkan"},
				{Section: "A", Idx: 0, Text: "hipertensi", EvidenceItemIndexes: []int{1}, Flagged: true},
				{Section: "P", Idx: 0, Text: "Tidak disebutkan"},
			}})
	}))
	mux.HandleFunc("GET /ai/v1/terminology/{system}/codes/{code}", wrap("code", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("code") == "I10" {
			js(w, aiclient.CodeRef{Code: "I10", Display: "Essential (primary) hypertension"})
			return
		}
		http.Error(w, "not found", 404)
	}))
	mux.HandleFunc("GET /ai/v1/terminology/{system}/search", wrap("search", func(w http.ResponseWriter, _ *http.Request) {
		js(w, []aiclient.CodeRef{{Code: "I10", Display: "Essential (primary) hypertension"}})
	}))
	mux.HandleFunc("POST /ai/v1/warmup", wrap("warmup", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) }))
	return mux
}

type client struct {
	t   *testing.T
	srv http.Handler
}

type env struct {
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func (c *client) do(method, path string, body any, auth map[string]string) (int, env) {
	var rd io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case *bytes.Buffer:
		rd = b
	default:
		raw, _ := json.Marshal(b)
		rd, ct = bytes.NewReader(raw), "application/json"
	}
	req := httptest.NewRequest(method, path, rd)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range auth {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	c.srv.ServeHTTP(rec, req)
	var e env
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return rec.Code, e
}

func (c *client) ok(method, path string, body any, auth map[string]string, want int, out any) {
	c.t.Helper()
	code, e := c.do(method, path, body, auth)
	require.Equal(c.t, want, code, "%s %s -> %s", method, path, string(e.Data)+errCode(e))
	if out != nil {
		require.NoError(c.t, json.Unmarshal(e.Data, out))
	}
}

func errCode(e env) string {
	if e.Error != nil {
		return " error=" + e.Error.Code
	}
	return ""
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func resetDB(t *testing.T, url string) {
	pool, err := database.NewPool(context.Background(), url)
	require.NoError(t, err)
	defer pool.Close()
	for _, s := range []string{"visit", "audit", "consult", "account", "tenant"} {
		_, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+s+" CASCADE")
		require.NoError(t, err)
	}
	_, err = pool.Exec(context.Background(), "DROP TABLE IF EXISTS public.schema_migrations")
	require.NoError(t, err)
}

func TestEndToEnd(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL tidak di-set")
	}
	password.Params.Memory, password.Params.Iterations, password.Params.Parallelism = 8*1024, 1, 1
	resetDB(t, dbURL)
	require.NoError(t, database.MigrateUp(dbURL))

	ai := &fakeAI{t: t}
	aiSrv := httptest.NewServer(ai.handler())
	defer aiSrv.Close()

	var hookMu sync.Mutex
	var hooks []*http.Request
	var hookBodies [][]byte
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hookMu.Lock()
		hooks, hookBodies = append(hooks, r), append(hookBodies, b)
		hookMu.Unlock()
		w.WriteHeader(200)
	}))
	defer hookSrv.Close()

	audioDir := t.TempDir()
	t.Setenv("DATABASE_URL", dbURL)
	t.Setenv("JWT_SECRET", "test-jwt-secret-0123456789abcdef0123456789")
	t.Setenv("API_KEY_PEPPER", "test-pepper-0123456789abcdef")
	t.Setenv("AI_SERVICE_KEY", serviceKey)
	t.Setenv("AI_BACKEND_URL", aiSrv.URL)
	t.Setenv("AUDIO_DIR", audioDir)
	t.Setenv("WORKER_POLL_INTERVAL", "200ms")
	t.Setenv("CORS_ALLOWED_ORIGINS", "http://localhost:5173")
	t.Setenv("LOGIN_RATE_PER_MIN", "100") // test ini login berkali-kali dari satu IP
	t.Setenv("LOGIN_MAX_FAILURES", "3")
	cfg, err := config.Load()
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool, err := database.NewPool(ctx, dbURL)
	require.NoError(t, err)
	defer pool.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	aiClient := aiclient.New(cfg.AI)
	app, err := buildApp(cfg, log, pool, aiClient)
	require.NoError(t, err)
	stop := app.worker.Start(ctx)
	defer stop()
	router, err := newRouter(cfg, log, pool, aiClient, app)
	require.NoError(t, err)
	c := &client{t: t, srv: router}

	// --- superadmin dibuat langsung (seperti cmd/admin create-superadmin) ---
	var platformID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM tenant.client WHERE is_platform`).Scan(&platformID))
	_, err = app.users.Create(ctx, auditlog.Actor{Type: auditlog.ActorSystem}, platformID, users.CreateRequest{DisplayName: "SA", Email: "sa@platform.example", Password: "SuperAdmin-2026"})
	require.NoError(t, err)

	var tok struct {
		AccessToken        string `json:"access_token"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	// Kata sandi yang dipasang orang lain (CLI/admin) wajib diganti: sebelum itu hanya profil, ganti kata sandi, logout.
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "sa@platform.example", "password": "SuperAdmin-2026"}, nil, 200, &tok)
	require.True(t, tok.MustChangePassword)
	saTemp := bearer(tok.AccessToken)
	code, e := c.do("GET", "/api/v1/platform/hospitals", nil, saTemp)
	assert.Equal(t, 403, code)
	assert.Equal(t, "AUTH_PASSWORD_CHANGE_REQUIRED", e.Error.Code)
	var meTemp struct {
		MustChangePassword bool `json:"must_change_password"`
	}
	c.ok("GET", "/api/v1/me", nil, saTemp, 200, &meTemp)
	assert.True(t, meTemp.MustChangePassword)
	c.ok("POST", "/api/v1/me/password", map[string]any{"current_password": "SuperAdmin-2026", "new_password": "SuperBaru-2026"}, saTemp, 200, nil)
	code, _ = c.do("GET", "/api/v1/me", nil, saTemp)
	assert.Equal(t, 401, code, "ganti kata sandi mematikan semua token lama, termasuk yang dipakai saat mengganti")
	code, _ = c.do("POST", "/api/v1/auth/login", map[string]any{"username": "sa@platform.example", "password": "SuperAdmin-2026"}, nil)
	assert.Equal(t, 401, code, "kata sandi lama tidak berlaku")
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "sa@platform.example", "password": "SuperBaru-2026"}, nil, 200, &tok)
	assert.False(t, tok.MustChangePassword)
	sa := bearer(tok.AccessToken)
	code, _ = c.do("POST", "/api/v1/auth/login", map[string]any{"username": "sa@platform.example", "password": "salah"}, nil)
	assert.Equal(t, 401, code)

	// --- RS + admin pertama ---
	var hosp struct {
		ID    uuid.UUID `json:"id"`
		Admin struct {
			TemporaryPassword string `json:"temporary_password"`
		} `json:"admin"`
	}
	c.ok("POST", "/api/v1/platform/hospitals", map[string]any{"name": "rs-uji", "admin": map[string]any{"display_name": "Admin Uji", "email": "admin@rs-uji.example"}}, sa, 201, &hosp)
	require.NotEmpty(t, hosp.Admin.TemporaryPassword)
	// Test ini memanggil API RS ini lebih dari 60 kali dalam semenit (batas bawaan per RS).
	c.ok("PUT", "/api/v1/platform/hospitals/"+hosp.ID.String(), map[string]any{"rate_limit_per_min": 1000}, sa, 200, nil)
	code, e = c.do("POST", "/api/v1/platform/hospitals", map[string]any{"name": "rs-uji", "admin": map[string]any{"display_name": "x", "email": "y@z.example"}}, sa)
	assert.Equal(t, 409, code)
	assert.Equal(t, "HOSPITAL_NAME_TAKEN", e.Error.Code)
	var hospitals struct {
		Items []struct {
			Name         string `json:"name"`
			ActiveAdmins int    `json:"active_admins"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/platform/hospitals", nil, sa, 200, &hospitals)
	require.Len(t, hospitals.Items, 1)
	assert.Equal(t, 1, hospitals.Items[0].ActiveAdmins)
	c.ok("GET", "/api/v1/platform/system", nil, sa, 200, nil)

	// --- admin RS: ganti kata sandi, kunci API, dokter, webhook, origin ---
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "admin@rs-uji.example", "password": hosp.Admin.TemporaryPassword}, nil, 200, &tok)
	require.True(t, tok.MustChangePassword)
	c.ok("POST", "/api/v1/me/password", map[string]any{"current_password": hosp.Admin.TemporaryPassword, "new_password": "AdminBaru-2026"}, bearer(tok.AccessToken), 200, nil)
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "admin@rs-uji.example", "password": "AdminBaru-2026"}, nil, 200, &tok)
	adm := bearer(tok.AccessToken)
	var key struct {
		Key    string `json:"key"`
		Prefix string `json:"prefix"`
	}
	c.ok("POST", "/api/v1/admin/integration/keys", map[string]any{"label": "SIMRS"}, adm, 201, &key)
	apiKey := map[string]string{"X-API-Key": key.Key}
	c.ok("PUT", "/api/v1/admin/integration/webhook", map[string]any{"url": hookSrv.URL + "/hook"}, adm, 200, nil)
	c.ok("PUT", "/api/v1/admin/integration/origins", map[string]any{"origins": []string{"http://simrs.rs-uji.example"}}, adm, 200, nil)
	code, e = c.do("PUT", "/api/v1/admin/integration/origins", map[string]any{"origins": []string{"simrs.rs-uji.example"}}, adm)
	assert.Equal(t, 400, code)
	assert.Equal(t, "ORIGIN_INVALID", e.Error.Code)
	var secret struct {
		Secret string `json:"secret"`
	}
	c.ok("GET", "/api/v1/admin/integration/webhook-secret", nil, adm, 200, &secret)
	var doc struct {
		ID                uuid.UUID `json:"id"`
		TemporaryPassword string    `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Budi", "email": "budi@rs-uji.example", "simrs_user_id": "D-1"}, adm, 201, &doc)
	c.ok("POST", "/api/v1/admin/integration/test", nil, adm, 200, nil)
	var integ struct {
		Keys []struct {
			Prefix string `json:"prefix"`
		} `json:"keys"`
		Adapter string `json:"adapter"`
	}
	c.ok("GET", "/api/v1/admin/integration", nil, adm, 200, &integ)
	require.Len(t, integ.Keys, 1)
	assert.Equal(t, key.Prefix, integ.Keys[0].Prefix)
	assert.Equal(t, "internal", integ.Adapter, "adapter bawaan: antrean dari database")

	// --- unit dan antrean kunjungan: diisi admin RS dan SIMRS (kunci API), tidak ada data bawaan di kode ---
	var unit struct {
		ID     uuid.UUID `json:"id"`
		Active bool      `json:"active"`
	}
	c.ok("POST", "/api/v1/admin/units", map[string]any{"name": "Poli Umum"}, adm, 201, &unit)
	code, e = c.do("POST", "/api/v1/admin/units", map[string]any{"name": "poli umum"}, adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "VISIT_UNIT_NAME_TAKEN", e.Error.Code)
	var docLain struct {
		ID uuid.UUID `json:"id"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Lain", "email": "lain@rs-uji.example", "simrs_user_id": "D-9"}, adm, 201, &docLain)
	visit := func(noRawat string, doctor uuid.UUID, name string) map[string]any {
		return map[string]any{"no_rawat": noRawat, "unit_id": unit.ID, "doctor_id": doctor, "visit_time": "08:00", "patient_name": name,
			"patient_rm": "00-" + noRawat[len(noRawat)-4:], "sex": "L", "birth_date": "1974-03-02", "complaint": "kontrol"}
	}
	var v1 struct {
		ID        uuid.UUID `json:"id"`
		Unit      string    `json:"unit"`
		Doctor    string    `json:"doctor"`
		Age       int       `json:"age"`
		State     string    `json:"state"`
		VisitDate string    `json:"visit_date"`
	}
	c.ok("POST", "/api/v1/admin/visits", visit("2026/10/23/0001", doc.ID, "Pasien Satu"), adm, 201, &v1)
	assert.Equal(t, "Poli Umum", v1.Unit)
	assert.Equal(t, "dr. Budi", v1.Doctor)
	assert.Equal(t, "menunggu", v1.State)
	assert.Greater(t, v1.Age, 50)
	c.ok("POST", "/api/v1/admin/visits", visit("2026/10/23/0002", doc.ID, "Pasien Dua"), adm, 201, nil)
	c.ok("POST", "/api/v1/admin/visits", visit("2026/10/23/0009", docLain.ID, "Pasien Dokter Lain"), adm, 201, nil)
	var vBatal struct {
		ID uuid.UUID `json:"id"`
	}
	c.ok("POST", "/api/v1/admin/visits", visit("2026/10/23/0008", doc.ID, "Pasien Batal"), adm, 201, &vBatal)
	c.ok("PUT", "/api/v1/admin/visits/"+vBatal.ID.String(), map[string]any{"state": "batal"}, adm, 200, nil)
	code, e = c.do("POST", "/api/v1/admin/visits", visit("2026/10/23/0001", doc.ID, "Ganda"), adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "VISIT_NO_RAWAT_TAKEN", e.Error.Code)
	badVisit := visit("2026/10/23/0007", doc.ID, "Salah")
	badVisit["birth_date"] = "2999-01-01"
	code, e = c.do("POST", "/api/v1/admin/visits", badVisit, adm)
	assert.Equal(t, 400, code)
	assert.Equal(t, "VISIT_BIRTH_DATE_INVALID", e.Error.Code)
	badVisit = visit("2026/10/23/0007", uuid.New(), "Dokter RS lain")
	code, e = c.do("POST", "/api/v1/admin/visits", badVisit, adm)
	assert.Equal(t, 400, code)
	assert.Equal(t, "VISIT_DOCTOR_INVALID", e.Error.Code)
	code, _ = c.do("GET", "/api/v1/admin/visits", nil, sa)
	assert.Equal(t, 403, code, "superadmin tidak punya akses data pasien")
	// SIMRS mengirim antrean lewat kunci API: butir baru, pembaruan butir lama, dan butir salah dilaporkan per indeks.
	var synced struct {
		Received int `json:"received"`
		Saved    int `json:"saved"`
		Errors   []struct {
			Index int    `json:"index"`
			Code  string `json:"code"`
		} `json:"errors"`
	}
	syncItem := func(noRawat, unitName, doctor, name string) map[string]any {
		return map[string]any{"no_rawat": noRawat, "unit": unitName, "doctor_simrs_id": doctor, "visit_time": "09:30", "patient_name": name,
			"patient_rm": "00-77-01", "sex": "P", "birth_date": "1990-12-31"}
	}
	c.ok("POST", "/api/v1/visits/sync", map[string]any{"items": []any{
		syncItem("2026/10/23/0003", "Poli Anak", "D-1", "Pasien Tiga"),
		syncItem("2026/10/23/0002", "poli umum", "D-1", "Pasien Dua (diperbarui SIMRS)"),
		syncItem("2026/10/23/0006", "Poli Anak", "D-TIDAK-ADA", "Dokter tak dikenal"),
		syncItem("", "Poli Anak", "D-1", "Tanpa nomor rawat"),
	}}, apiKey, 200, &synced)
	assert.Equal(t, 4, synced.Received)
	assert.Equal(t, 2, synced.Saved)
	require.Len(t, synced.Errors, 2)
	assert.Equal(t, 2, synced.Errors[0].Index)
	assert.Equal(t, "VISIT_DOCTOR_INVALID", synced.Errors[0].Code)
	assert.Equal(t, "VISIT_NO_RAWAT_INVALID", synced.Errors[1].Code)
	code, _ = c.do("POST", "/api/v1/visits/sync", map[string]any{"items": []any{syncItem("x", "y", "D-1", "z")}}, adm)
	assert.Equal(t, 403, code, "sinkronisasi hanya untuk kunci API")
	var units struct {
		Total int `json:"total"`
	}
	c.ok("GET", "/api/v1/admin/units", nil, adm, 200, &units)
	assert.Equal(t, 2, units.Total, "unit baru dari sinkronisasi dibuat; 'poli umum' memakai unit yang sudah ada")
	var visits struct {
		Total int `json:"total"`
		Items []struct {
			NoRawat     string `json:"no_rawat"`
			PatientName string `json:"patient_name"`
			State       string `json:"state"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/visits", nil, adm, 200, &visits)
	assert.Equal(t, 5, visits.Total)
	c.ok("GET", "/api/v1/admin/visits?doctor_id="+docLain.ID.String(), nil, adm, 200, &visits)
	assert.Equal(t, 1, visits.Total)
	c.ok("GET", "/api/v1/admin/visits?date=2020-01-01", nil, adm, 200, &visits)
	assert.Zero(t, visits.Total, "tanggal lain: kosong")

	// --- retensi: kunjungan lama (identitas pasien) dihapus berkala; kunjungan hari ini tetap ---
	lama := visit("2020/01/01/0001", doc.ID, "Pasien Lama")
	lama["visit_date"] = "2020-01-01"
	c.ok("POST", "/api/v1/admin/visits", lama, adm, 201, nil)
	purged, err := app.visits.PurgeExpired(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, purged)
	c.ok("GET", "/api/v1/admin/visits?date=2020-01-01", nil, adm, 200, &visits)
	assert.Zero(t, visits.Total, "kunjungan lewat masa simpan terhapus")
	c.ok("GET", "/api/v1/admin/visits", nil, adm, 200, &visits)
	assert.Equal(t, 5, visits.Total, "kunjungan hari ini tidak tersentuh")
	code, e = c.do("GET", "/api/v1/queue", nil, sa)
	assert.Equal(t, 403, code, "superadmin tidak punya akses data klinis")
	assert.Equal(t, "FORBIDDEN", e.Error.Code, "superadmin tidak memegang queue:view")

	// --- dokter: sesi, audio, selesai, pipeline ---
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "budi@rs-uji.example", "password": doc.TemporaryPassword}, nil, 200, &tok)
	require.True(t, tok.MustChangePassword)
	code, e = c.do("GET", "/api/v1/queue", nil, bearer(tok.AccessToken))
	assert.Equal(t, 403, code)
	assert.Equal(t, "AUTH_PASSWORD_CHANGE_REQUIRED", e.Error.Code)
	c.ok("POST", "/api/v1/me/password", map[string]any{"current_password": doc.TemporaryPassword, "new_password": "DokterBaru-2026"}, bearer(tok.AccessToken), 200, nil)
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "budi@rs-uji.example", "password": "DokterBaru-2026"}, nil, 200, &tok)
	dr := bearer(tok.AccessToken)
	var me struct {
		Client string `json:"client"`
		Role   string `json:"role"`
	}
	c.ok("GET", "/api/v1/me", nil, dr, 200, &me)
	assert.Equal(t, "rs-uji", me.Client)
	assert.Equal(t, "dokter", me.Role)
	code, _ = c.do("GET", "/api/v1/admin/users", nil, dr)
	assert.Equal(t, 403, code, "dokter bukan admin")
	var q0 struct {
		Supported bool   `json:"supported"`
		Unit      string `json:"unit"`
		Items     []struct {
			NoRawat string `json:"no_rawat"`
			Name    string `json:"name"`
			Time    string `json:"time"`
			Age     int    `json:"age"`
			State   string `json:"state"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/queue", nil, dr, 200, &q0)
	assert.True(t, q0.Supported)
	require.Len(t, q0.Items, 3, "hanya kunjungan dokter ini hari ini, tanpa yang batal dan tanpa pasien dokter lain")
	assert.Equal(t, "2026/10/23/0001", q0.Items[0].NoRawat)
	assert.Equal(t, "Pasien Satu", q0.Items[0].Name)
	assert.Equal(t, "08:00", q0.Items[0].Time)
	assert.Equal(t, "Pasien Dua (diperbarui SIMRS)", q0.Items[1].Name, "sinkronisasi memperbarui kunjungan yang sudah ada")
	assert.Contains(t, q0.Unit, "Poli Umum")
	assert.Contains(t, q0.Unit, "Poli Anak")
	for _, noRawat := range []string{"2026/10/23/0009", "2026/10/23/0008"} { // pasien dokter lain; kunjungan dibatalkan
		code, e = c.do("POST", "/api/v1/sessions", map[string]any{"no_rawat": noRawat, "consent": map[string]any{"given": true, "recorded_by": "perawat"}}, dr)
		assert.Equal(t, 403, code, noRawat)
		assert.Equal(t, "SESSION_PATIENT_ACCESS_DENIED", e.Error.Code)
	}

	var sess struct {
		ID     uuid.UUID `json:"id"`
		Status string    `json:"status"`
	}
	code, e = c.do("POST", "/api/v1/sessions", map[string]any{"no_rawat": "2026/10/23/0001", "consent": map[string]any{"given": false, "recorded_by": "perawat"}}, dr)
	assert.Equal(t, 400, code)
	assert.Equal(t, "SESSION_CONSENT_REQUIRED", e.Error.Code)
	c.ok("POST", "/api/v1/sessions", map[string]any{"no_rawat": "2026/10/23/0001", "consent": map[string]any{"given": true, "recorded_by": "perawat"}}, dr, 201, &sess)
	assert.Equal(t, "recording", sess.Status)
	sid := sess.ID.String()

	c.ok("POST", "/api/v1/sessions/"+sid+"/warmup", nil, dr, 202, nil)
	code, e = c.do("POST", "/api/v1/sessions/"+sid+"/finish", nil, dr) // belum ada audio: tetap boleh selesai? Tidak: audio diunggah dulu di alur normal
	assert.Equal(t, 202, code)
	// Sesi tanpa audio: pipeline gagal "skipped_stt_empty" -> status failed (dokter isi manual). Pakai sesi ini untuk uji alur gagal.
	waitStatus(t, c, dr, sid, "failed")
	var review struct {
		Notices []string `json:"notices"`
	}
	c.ok("GET", "/api/v1/sessions/"+sid+"/review", nil, dr, 200, &review)
	assert.Contains(t, review.Notices, "stt_kosong_isi_manual")

	// Sesi kedua dengan audio.
	c.ok("POST", "/api/v1/sessions", map[string]any{"no_rawat": "2026/10/23/0002", "consent": map[string]any{"given": true, "recorded_by": "perawat"}}, dr, 201, &sess)
	sid = sess.ID.String()
	body, ct := multipartAudio(t, map[string]string{"dokter": "dokter.wav", "pasien": "pasien.wav"})
	var up struct {
		Received []string `json:"received"`
	}
	c.ok("POST", "/api/v1/sessions/"+sid+"/audio", body, map[string]string{"Authorization": dr["Authorization"], "Content-Type": ct}, 200, &up)
	assert.ElementsMatch(t, []string{"dokter", "pasien"}, up.Received)
	bad, bct := multipartAudio(t, map[string]string{"dokter": "dokter.exe"})
	code, e = c.do("POST", "/api/v1/sessions/"+sid+"/audio", bad, map[string]string{"Authorization": dr["Authorization"], "Content-Type": bct})
	assert.Equal(t, 415, code)
	assert.Equal(t, "AUDIO_UNSUPPORTED_TYPE", e.Error.Code)
	entries, _ := os.ReadDir(filepath.Join(audioDir, sid))
	assert.Len(t, entries, 2)

	c.ok("POST", "/api/v1/sessions/"+sid+"/finish", nil, dr, 202, nil)
	code, e = c.do("POST", "/api/v1/sessions/"+sid+"/finish", nil, dr)
	assert.Equal(t, 409, code)
	assert.Equal(t, "SESSION_NOT_RECORDING", e.Error.Code)
	waitStatus(t, c, dr, sid, "review")
	_, statErr := os.Stat(filepath.Join(audioDir, sid))
	assert.True(t, os.IsNotExist(statErr), "audio asli dihapus setelah STT")

	var full struct {
		Session struct {
			Jobs []struct {
				Kind, Status string
			} `json:"jobs"`
		} `json:"session"`
		Transcript struct {
			Segments []struct {
				Speaker string `json:"speaker"`
				Text    string `json:"text"`
			} `json:"segments"`
		} `json:"transcript"`
		Items []struct {
			ID      uuid.UUID `json:"id"`
			Field   string    `json:"field"`
			Verdict string    `json:"verdict"`
		} `json:"items"`
		Missed []struct {
			Mention string `json:"mention"`
		} `json:"missed"`
		Codes []struct {
			ID               uuid.UUID `json:"id"`
			ItemID           uuid.UUID `json:"item_id"`
			State            string    `json:"state"`
			SuggestedDisplay string    `json:"suggested_display"`
		} `json:"codes"`
		SOAP struct {
			ID        uuid.UUID `json:"id"`
			Source    string    `json:"source"`
			Sentences []struct {
				ID              uuid.UUID   `json:"id"`
				Section         string      `json:"section"`
				Text            string      `json:"text"`
				Flagged         bool        `json:"flagged"`
				EvidenceItemIDs []uuid.UUID `json:"evidence_item_ids"`
			} `json:"sentences"`
		} `json:"soap"`
	}
	c.ok("GET", "/api/v1/sessions/"+sid+"/review", nil, dr, 200, &full)
	assert.Len(t, full.Transcript.Segments, 4)
	assert.Equal(t, "dokter", full.Transcript.Segments[0].Speaker)
	require.Len(t, full.Items, 2)
	assert.Equal(t, "ditandai", full.Items[1].Verdict)
	require.Len(t, full.Missed, 1)
	require.Len(t, full.Codes, 1)
	assert.Equal(t, full.Items[1].ID, full.Codes[0].ItemID, "saran kode merujuk butir diagnosis lewat indeks -> id")
	assert.Equal(t, "saran", full.Codes[0].State)
	assert.Equal(t, "ai", full.SOAP.Source)
	require.Len(t, full.SOAP.Sentences, 4)
	assert.Equal(t, []uuid.UUID{full.Items[0].ID}, full.SOAP.Sentences[0].EvidenceItemIDs)
	assert.True(t, full.SOAP.Sentences[2].Flagged)
	for _, j := range full.Session.Jobs {
		assert.Equal(t, "succeeded", j.Status, j.Kind)
	}

	// --- kode: pilih, kode tak dikenal ditolak ---
	var codeOut struct {
		State        string `json:"state"`
		FinalDisplay string `json:"final_display"`
	}
	codeID := full.Codes[0].ID.String()
	code, e = c.do("PUT", "/api/v1/sessions/"+sid+"/codes/"+codeID, map[string]any{"code": "Z99"}, dr)
	assert.Equal(t, 400, code)
	assert.Equal(t, "CODE_NOT_IN_TERMINOLOGY", e.Error.Code)
	c.ok("PUT", "/api/v1/sessions/"+sid+"/codes/"+codeID, map[string]any{"code": "I10"}, dr, 200, &codeOut)
	assert.Equal(t, "dipilih_dokter", codeOut.State)
	assert.Equal(t, "Essential (primary) hypertension", codeOut.FinalDisplay)
	var search []struct{ Code string }
	c.ok("GET", "/api/v1/terminology/icd10/search?q=hiper", nil, dr, 200, &search)
	require.Len(t, search, 1)

	// --- SOAP: setujui versi AI ditolak; simpan versi dokter; flagged harus diakui ---
	code, e = c.do("POST", "/api/v1/sessions/"+sid+"/approve", map[string]any{"soap_id": full.SOAP.ID}, dr)
	assert.Equal(t, 409, code)
	assert.Equal(t, "SOAP_DOCTOR_VERSION_REQUIRED", e.Error.Code)
	var sentences []map[string]any
	for _, s := range full.SOAP.Sentences {
		sentences = append(sentences, map[string]any{"id": s.ID, "section": s.Section, "text": s.Text})
	}
	sentences = append(sentences, map[string]any{"section": "P", "text": "Amlodipine 5 mg sekali sehari"})
	var saved struct {
		ID        uuid.UUID `json:"id"`
		Version   int       `json:"version"`
		Sentences []struct {
			Section string `json:"section"`
			Origin  string `json:"origin"`
			Text    string `json:"text"`
		} `json:"sentences"`
	}
	c.ok("PUT", "/api/v1/sessions/"+sid+"/soap", map[string]any{"sentences": sentences}, dr, 200, &saved)
	assert.Equal(t, 2, saved.Version)
	origins := map[string]string{}
	for _, s := range saved.Sentences {
		origins[s.Section+":"+s.Text] = s.Origin
	}
	assert.Equal(t, "ai", origins["A:hipertensi"])
	assert.Equal(t, "dokter_baru", origins["P:Amlodipine 5 mg sekali sehari"])
	code, e = c.do("POST", "/api/v1/sessions/"+sid+"/approve", map[string]any{"soap_id": saved.ID}, dr)
	assert.Equal(t, 409, code)
	assert.Equal(t, "SOAP_FLAGGED_NOT_ACKNOWLEDGED", e.Error.Code)
	c.ok("POST", "/api/v1/sessions/"+sid+"/approve", map[string]any{"soap_id": saved.ID, "acknowledge_flagged": true}, dr, 200, nil)
	code, _ = c.do("PUT", "/api/v1/sessions/"+sid+"/soap", map[string]any{"sentences": sentences}, dr)
	assert.Equal(t, 409, code, "setelah disetujui tidak bisa disunting")

	// --- kirim ke SIMRS (mock), idempoten ---
	var sub struct {
		Status       string    `json:"status"`
		SubmissionID uuid.UUID `json:"submission_id"`
		Idempotent   bool      `json:"idempotent"`
	}
	c.ok("POST", "/api/v1/sessions/"+sid+"/submit", nil, dr, 200, &sub)
	assert.Equal(t, "submitted", sub.Status)
	first := sub.SubmissionID
	c.ok("POST", "/api/v1/sessions/"+sid+"/submit", nil, dr, 200, &sub)
	assert.True(t, sub.Idempotent)
	assert.Equal(t, first, sub.SubmissionID)
	var subs struct {
		Total int `json:"total"`
		Items []struct {
			Status   string `json:"status"`
			CanRetry bool   `json:"can_retry"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/integration/submissions", nil, adm, 200, &subs)
	require.Equal(t, 1, subs.Total)
	assert.Equal(t, "succeeded", subs.Items[0].Status)
	assert.False(t, subs.Items[0].CanRetry)

	// --- daftar & antrean & audit ---
	var list struct {
		Total int `json:"total"`
		Items []struct {
			Status string `json:"status"`
			ICD10  string `json:"icd10"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/sessions?status=submitted", nil, dr, 200, &list)
	require.Equal(t, 1, list.Total)
	assert.Equal(t, "I10", list.Items[0].ICD10)
	var queue struct {
		Supported bool `json:"supported"`
		Items     []struct {
			NoRawat string `json:"no_rawat"`
			State   string `json:"state"`
		} `json:"items"`
		Stats struct{ Review int }
	}
	c.ok("GET", "/api/v1/queue", nil, dr, 200, &queue)
	assert.True(t, queue.Supported)
	states := map[string]string{}
	for _, it := range queue.Items {
		states[it.NoRawat] = it.State
	}
	assert.Equal(t, "selesai", states["2026/10/23/0002"], "status antrean mengikuti sesi MedVoice")
	assert.Equal(t, "menunggu", states["2026/10/23/0003"])
	var sessAudit []struct {
		Action string `json:"action"`
	}
	c.ok("GET", "/api/v1/sessions/"+sid+"/audit", nil, dr, 200, &sessAudit)
	actions := map[string]bool{}
	for _, a := range sessAudit {
		actions[a.Action] = true
	}
	for _, want := range []string{"session.create", "audio.upload", "session.finish", "audio.deleted", "soap.ai_generated", "review.view", "code.set", "soap.edit", "soap.approve", "simrs.submit"} {
		assert.True(t, actions[want], want)
	}
	var adminAudit struct {
		Total int `json:"total"`
		Items []struct {
			Label string `json:"label"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/audit?group=klinis", nil, adm, 200, &adminAudit)
	assert.Greater(t, adminAudit.Total, 5)
	code, _ = c.do("GET", "/api/v1/admin/audit.csv", nil, adm)
	assert.Equal(t, 200, code)

	// --- webhook: session.processed + session.approved + session.submitted, bertanda tangan ---
	deadline := time.Now().Add(20 * time.Second)
	for {
		hookMu.Lock()
		n := len(hooks)
		hookMu.Unlock()
		if n >= 4 || time.Now().After(deadline) { // 2 sesi processed + approved + submitted
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	hookMu.Lock()
	defer hookMu.Unlock()
	require.GreaterOrEqual(t, len(hooks), 4, "webhook terkirim")
	events := map[string]int{}
	for i, r := range hooks {
		events[r.Header.Get("X-MedVoice-Event")]++
		sig := apikey.SignWebhook(secret.Secret, r.Header.Get("X-MedVoice-Timestamp"), hookBodies[i])
		assert.Equal(t, sig, r.Header.Get("X-MedVoice-Signature"), "tanda tangan cocok dengan rahasia dari halaman admin")
		assert.NotContains(t, string(hookBodies[i]), "demam", "payload tanpa data klinis")
	}
	assert.Equal(t, 2, events["session.processed"])
	assert.Equal(t, 1, events["session.approved"])
	assert.Equal(t, 1, events["session.submitted"])

	// --- kunci API: sesi atas nama dokter SIMRS, token widget hanya untuk sesi itu ---
	c.ok("POST", "/api/v1/sessions", map[string]any{"no_rawat": "2026/10/23/0003", "consent": map[string]any{"given": true, "recorded_by": "SIMRS"},
		"doctor": map[string]any{"simrs_user_id": "D-1", "display_name": "dr. Budi"}}, apiKey, 201, &sess)
	var widget struct {
		Token string `json:"token"`
	}
	c.ok("POST", "/api/v1/sessions/"+sess.ID.String()+"/widget-token", nil, apiKey, 200, &widget)
	w := bearer(widget.Token)
	c.ok("GET", "/api/v1/sessions/"+sess.ID.String(), nil, w, 200, nil)
	code, _ = c.do("GET", "/api/v1/sessions/"+sid, nil, w)
	assert.Equal(t, 404, code, "token widget tidak melihat sesi lain")
	code, e = c.do("POST", "/api/v1/sessions", map[string]any{"no_rawat": "x", "consent": map[string]any{"given": true, "recorded_by": "y"}}, w)
	assert.Equal(t, 403, code)
	assert.Equal(t, "SESSION_SCOPED_TOKEN", e.Error.Code)
	code, _ = c.do("POST", "/api/v1/sessions/"+sess.ID.String()+"/widget-token", nil, dr)
	assert.Equal(t, 403, code, "hanya kunci API")
	code, _ = c.do("GET", "/api/v1/sessions/"+sess.ID.String(), nil, map[string]string{"X-API-Key": "mvk_salah"})
	assert.Equal(t, 401, code)

	// --- origin per RS ditegakkan pada request browser ---
	req := httptest.NewRequest("GET", "/api/v1/me", nil)
	req.Header.Set("Authorization", dr["Authorization"])
	req.Header.Set("Origin", "http://lain.example")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, 403, rec.Code)
	req.Header.Set("Origin", "http://simrs.rs-uji.example")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, 200, rec.Code)
	assert.Equal(t, "http://simrs.rs-uji.example", rec.Header().Get("Access-Control-Allow-Origin"))

	// --- RBAC: izin, peran buatan RS, pencegahan eskalasi, penjaga pengelola terakhir ---
	// Izin peran bawaan di database sama dengan yang dipakai unit test (testutil.SystemRolePermissions).
	for role, want := range testutil.SystemRolePermissions {
		var got []string
		require.NoError(t, pool.QueryRow(ctx, `SELECT ARRAY(SELECT permission_code FROM account.role_permission WHERE role_code = $1 ORDER BY 1)`, role).Scan(&got))
		assert.ElementsMatch(t, want, got, "izin peran %s", role)
	}
	var mePerm struct {
		Role        string   `json:"role"`
		Permissions []string `json:"permissions"`
	}
	c.ok("GET", "/api/v1/me", nil, sa, 200, &mePerm)
	assert.ElementsMatch(t, testutil.SystemRolePermissions["superadmin"], mePerm.Permissions)
	code, _ = c.do("GET", "/api/v1/admin/integration", nil, sa)
	assert.Equal(t, 403, code, "integrasi adalah milik tiap RS, bukan platform")
	c.ok("GET", "/api/v1/platform/system", nil, sa, 200, nil)
	c.ok("GET", "/api/v1/me", nil, dr, 200, &mePerm)
	assert.ElementsMatch(t, testutil.SystemRolePermissions["dokter"], mePerm.Permissions)

	var roleList struct {
		CanManage bool `json:"can_manage"`
		Roles     []struct {
			Code        string   `json:"code"`
			Label       string   `json:"label"`
			IsSystem    bool     `json:"is_system"`
			Permissions []string `json:"permissions"`
			Users       int      `json:"users"`
		} `json:"roles"`
		Permissions []struct {
			Code string `json:"code"`
		} `json:"permissions"`
	}
	c.ok("GET", "/api/v1/admin/roles", nil, adm, 200, &roleList)
	assert.True(t, roleList.CanManage)
	require.Len(t, roleList.Roles, 2, "peran bawaan RS: dokter dan admin (superadmin bukan peran RS)")
	assert.Equal(t, "dokter", roleList.Roles[0].Code)
	assert.True(t, roleList.Roles[0].IsSystem)
	assert.Len(t, roleList.Permissions, 12, "katalog izin rumah sakit")
	var perawatRole struct {
		Code        string   `json:"code"`
		Permissions []string `json:"permissions"`
	}
	c.ok("POST", "/api/v1/admin/roles", map[string]any{"name": "perawat", "label": "Perawat", "description": "merekam, tidak menyetujui",
		"permissions": []string{"queue:view", "session:record", "session:read"}}, adm, 201, &perawatRole)
	require.NotEmpty(t, perawatRole.Code)
	code, e = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "perawat", "label": "Perawat Dua"}, adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "ROLE_NAME_TAKEN", e.Error.Code)
	code, e = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "Perawat IGD"}, adm)
	assert.Equal(t, 400, code, "kode role harus huruf kecil tanpa spasi")
	assert.Equal(t, "ROLE_NAME_INVALID", e.Error.Code)
	code, e = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "ngawur", "permissions": []string{"hospital:manage"}}, adm)
	assert.Equal(t, 403, code, "izin platform: admin RS tidak memegangnya")
	assert.Equal(t, "ROLE_ESCALATION", e.Error.Code)
	code, e = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "ngawur", "permissions": []string{"tidak:ada"}}, adm)
	assert.Equal(t, 400, code, "izin tak dikenal adalah kesalahan input, bukan soal hak akses")
	assert.Equal(t, "ROLE_PERMISSION_INVALID", e.Error.Code)
	code, e = c.do("PUT", "/api/v1/admin/roles/dokter", map[string]any{"label": "Dokter Baru"}, adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "ROLE_SYSTEM_LOCKED", e.Error.Code)
	code, _ = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "xx", "permissions": []string{"queue:view"}}, dr)
	assert.Equal(t, 403, code, "dokter tidak memegang role:manage")

	// Pengguna dengan peran buatan: hanya izin peran itu yang berlaku.
	login := func(email, temp, final string) map[string]string {
		c.ok("POST", "/api/v1/auth/login", map[string]any{"username": email, "password": temp}, nil, 200, &tok)
		c.ok("POST", "/api/v1/me/password", map[string]any{"current_password": temp, "new_password": final}, bearer(tok.AccessToken), 200, nil)
		c.ok("POST", "/api/v1/auth/login", map[string]any{"username": email, "password": final}, nil, 200, &tok)
		return bearer(tok.AccessToken)
	}
	var ners struct {
		ID                uuid.UUID `json:"id"`
		TemporaryPassword string    `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "Ners Ani", "email": "ani@rs-uji.example", "simrs_user_id": "N-1", "role": perawatRole.Code}, adm, 201, &ners)
	nurse := login("ani@rs-uji.example", ners.TemporaryPassword, "PerawatBaru-2026")
	c.ok("GET", "/api/v1/me", nil, nurse, 200, &mePerm)
	assert.Equal(t, perawatRole.Code, mePerm.Role)
	assert.ElementsMatch(t, []string{"queue:view", "session:record", "session:read"}, mePerm.Permissions)
	c.ok("GET", "/api/v1/queue", nil, nurse, 200, nil)
	c.ok("GET", "/api/v1/sessions", nil, nurse, 200, nil)
	missing := "/api/v1/sessions/" + uuid.NewString()
	code, e = c.do("POST", missing+"/approve", nil, nurse)
	assert.Equal(t, 403, code, "perawat tidak boleh menyetujui SOAP")
	assert.Equal(t, "FORBIDDEN", e.Error.Code)
	code, _ = c.do("PUT", missing+"/soap", map[string]any{}, nurse)
	assert.Equal(t, 403, code)
	code, _ = c.do("GET", "/api/v1/admin/users", nil, nurse)
	assert.Equal(t, 403, code)
	// Mengubah izin peran langsung berlaku untuk penggunanya (token yang sama, tanpa login ulang).
	c.ok("PUT", "/api/v1/admin/roles/"+perawatRole.Code, map[string]any{"permissions": []string{"queue:view", "session:record", "session:read", "soap:approve"}}, adm, 200, nil)
	code, _ = c.do("POST", missing+"/approve", nil, nurse)
	assert.NotEqual(t, 403, code, "izin sudah ada: tidak lagi ditolak karena hak akses (sesinya sendiri memang tidak ada)")
	code, e = c.do("DELETE", "/api/v1/admin/roles/"+perawatRole.Code, nil, adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "ROLE_IN_USE", e.Error.Code)
	c.ok("GET", "/api/v1/admin/roles", nil, adm, 200, &roleList)
	require.Len(t, roleList.Roles, 3)
	assert.Equal(t, 1, roleList.Roles[2].Users)

	// Eskalasi: pengelola pengguna tanpa izin administratif lain tidak bisa mengangkat orang menjadi admin.
	var hrRole struct {
		Code string `json:"code"`
	}
	c.ok("POST", "/api/v1/admin/roles", map[string]any{"name": "kepegawaian", "label": "Kepegawaian", "permissions": []string{"user:manage"}}, adm, 201, &hrRole)
	var hrUser struct {
		TemporaryPassword string `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "Bu HR", "email": "hr@rs-uji.example", "role": hrRole.Code}, adm, 201, &hrUser)
	hr := login("hr@rs-uji.example", hrUser.TemporaryPassword, "Kepegawaian-2026")
	code, e = c.do("POST", "/api/v1/admin/users", map[string]any{"display_name": "Admin Gelap", "email": "gelap@rs-uji.example", "role": "admin"}, hr)
	assert.Equal(t, 403, code)
	assert.Equal(t, "ROLE_ESCALATION", e.Error.Code)
	code, e = c.do("PUT", "/api/v1/admin/users/"+ners.ID.String(), map[string]any{"role": "admin"}, hr)
	assert.Equal(t, 403, code)
	assert.Equal(t, "ROLE_ESCALATION", e.Error.Code)
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Baru", "email": "baru@rs-uji.example", "simrs_user_id": "D-5", "role": "dokter"}, hr, 201, nil)

	// Hapus akun: hanya yang salah dibuat dan belum pernah login; yang sudah dipakai dinonaktifkan saja.
	var typo struct {
		ID uuid.UUID `json:"id"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Salah Ketik", "email": "salah@rs-uji.example", "role": "dokter"}, adm, 201, &typo)
	code, _ = c.do("DELETE", "/api/v1/admin/users/"+typo.ID.String(), nil, dr)
	assert.Equal(t, 403, code, "dokter tidak memegang user:manage")
	c.ok("DELETE", "/api/v1/admin/users/"+typo.ID.String(), nil, adm, 200, nil)
	code, _ = c.do("GET", "/api/v1/admin/users/"+typo.ID.String(), nil, adm)
	assert.Equal(t, 404, code, "akun benar-benar hilang")
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Benar", "email": "salah@rs-uji.example", "role": "dokter"}, adm, 201, nil)
	code, e = c.do("DELETE", "/api/v1/admin/users/"+ners.ID.String(), nil, adm)
	assert.Equal(t, 409, code, "sudah pernah login: tidak boleh dihapus")
	assert.Equal(t, "USER_IN_USE", e.Error.Code)
	c.ok("GET", "/api/v1/admin/roles", nil, hr, 200, &roleList)
	assert.False(t, roleList.CanManage, "boleh melihat daftar peran untuk memilih, tidak boleh mengubahnya")
	code, _ = c.do("POST", "/api/v1/admin/roles", map[string]any{"name": "yy", "permissions": []string{"queue:view"}}, hr)
	assert.Equal(t, 403, code)
	code, _ = c.do("GET", "/api/v1/admin/audit", nil, hr)
	assert.Equal(t, 403, code, "tanpa audit:read")
	// Superadmin melihat dan mengelola peran RS lewat pintu platform; peran itu milik RS tersebut, bukan platform.
	proles := "/api/v1/platform/hospitals/" + hosp.ID.String() + "/roles"
	c.ok("GET", proles, nil, sa, 200, &roleList)
	assert.True(t, roleList.CanManage)
	assert.Len(t, roleList.Roles, 4, "dokter, admin, dan dua peran buatan RS ini")
	var auditor struct {
		Code string `json:"code"`
	}
	c.ok("POST", proles, map[string]any{"name": "auditor"}, sa, 201, &auditor)
	c.ok("PUT", proles+"/"+auditor.Code, map[string]any{"permissions": []string{"audit:read"}}, sa, 200, nil)
	c.ok("PUT", proles+"/"+auditor.Code, map[string]any{"description": "hanya membaca log audit"}, sa, 200, nil)
	c.ok("GET", "/api/v1/admin/roles", nil, adm, 200, &roleList)
	assert.Len(t, roleList.Roles, 5, "admin RS melihat peran yang dibuat superadmin untuk RS-nya")
	c.ok("GET", "/api/v1/admin/roles", nil, sa, 200, &roleList)
	require.Len(t, roleList.Roles, 1, "client platform: hanya peran superadmin")
	assert.False(t, roleList.CanManage, "peran platform tidak bisa diubah")
	code, _ = c.do("GET", "/api/v1/platform/hospitals/"+uuid.NewString()+"/roles", nil, sa)
	assert.Equal(t, 404, code, "RS tidak dikenal")
	c.ok("DELETE", proles+"/"+auditor.Code, nil, sa, 200, nil)
	// Superadmin "bisa semuanya": dengan memilih RS sebagai konteks (header), ia bekerja sebagai pengelola penuh RS itu.
	inRS := map[string]string{"Authorization": sa["Authorization"], "X-MedVoice-Hospital": hosp.ID.String()}
	var meCtx struct {
		Client         string   `json:"client"`
		ActingHospital string   `json:"acting_hospital"`
		Permissions    []string `json:"permissions"`
	}
	c.ok("GET", "/api/v1/me", nil, inRS, 200, &meCtx)
	assert.Equal(t, "rs-uji", meCtx.ActingHospital)
	assert.Contains(t, meCtx.Permissions, "visit:manage")
	assert.Contains(t, meCtx.Permissions, "hospital:manage")
	c.ok("GET", "/api/v1/admin/integration", nil, inRS, 200, &integ)
	require.Len(t, integ.Keys, 1, "integrasi milik rs-uji, bukan client platform")
	c.ok("GET", "/api/v1/admin/visits", nil, inRS, 200, &visits)
	assert.Equal(t, 5, visits.Total, "antrean rs-uji")
	c.ok("GET", "/api/v1/admin/settings", nil, inRS, 200, nil)
	c.ok("GET", "/api/v1/admin/roles", nil, inRS, 200, &roleList)
	assert.True(t, roleList.CanManage)
	var unitByPlatform struct {
		ID uuid.UUID `json:"id"`
	}
	c.ok("POST", "/api/v1/admin/units", map[string]any{"name": "Poli Gigi"}, inRS, 201, &unitByPlatform)
	c.ok("GET", "/api/v1/queue", nil, inRS, 200, nil)
	var ctxAudit struct {
		Items []struct {
			Action  string `json:"action"`
			ActorID string `json:"actor_id"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/audit?limit=5", nil, adm, 200, &ctxAudit)
	require.NotEmpty(t, ctxAudit.Items)
	assert.Equal(t, "visit.unit_created", ctxAudit.Items[0].Action, "tindakan superadmin tercatat di audit RS itu")
	code, e = c.do("GET", "/api/v1/admin/visits", nil, map[string]string{"Authorization": adm["Authorization"], "X-MedVoice-Hospital": hosp.ID.String()})
	assert.Equal(t, 403, code, "admin RS tidak bisa memakai konteks RS")
	assert.Equal(t, "HOSPITAL_CONTEXT_FORBIDDEN", e.Error.Code)
	code, e = c.do("GET", "/api/v1/me", nil, map[string]string{"Authorization": sa["Authorization"], "X-MedVoice-Hospital": uuid.NewString()})
	assert.Equal(t, 404, code)
	assert.Equal(t, "HOSPITAL_NOT_FOUND", e.Error.Code)
	code, _ = c.do("GET", "/api/v1/admin/visits", nil, sa)
	assert.Equal(t, 403, code, "tanpa konteks RS: client platform tidak punya data pasien")
	// Superadmin boleh memasang peran RS apa pun lewat pintu platform.
	c.ok("PUT", "/api/v1/platform/hospitals/"+hosp.ID.String()+"/users/"+ners.ID.String(), map[string]any{"role": "dokter"}, sa, 200, nil)
	c.ok("DELETE", "/api/v1/admin/roles/"+perawatRole.Code, nil, adm, 200, nil)
	code, _ = c.do("DELETE", "/api/v1/admin/roles/"+perawatRole.Code, nil, adm)
	assert.Equal(t, 404, code)

	// Penjaga database: client tidak boleh kehilangan pengelola pengguna aktif terakhirnya, lewat jalur apa pun.
	_, err = pool.Exec(ctx, `UPDATE account.users SET active = false WHERE client_id = $1`, platformID)
	require.Error(t, err)
	assert.True(t, database.IsCheckViolation(err, "users_last_manager"), err.Error())
	_, err = pool.Exec(ctx, `DELETE FROM account.role_permission WHERE role_code = 'superadmin' AND permission_code = 'user:manage'`)
	require.Error(t, err, "mencabut user:manage dari peran yang dipakai pengelola terakhir")
	assert.True(t, database.IsCheckViolation(err, "users_last_manager"), err.Error())
	_, err = pool.Exec(ctx, `INSERT INTO account.role_permission (role_code, permission_code) VALUES ('dokter', 'hospital:manage')`)
	require.Error(t, err, "izin platform tidak boleh masuk peran rumah sakit")
	_, err = pool.Exec(ctx, `UPDATE account.users SET role = $2 WHERE client_id = $1`, platformID, hrRole.Code)
	require.Error(t, err, "peran buatan RS tidak boleh dipakai di client lain")

	// --- kunci akun setelah gagal login berturut-turut (LOGIN_MAX_FAILURES=3), dibuka dengan reset oleh admin ---
	var doc2 struct {
		ID                uuid.UUID `json:"id"`
		TemporaryPassword string    `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users", map[string]any{"display_name": "dr. Sari", "email": "sari@rs-uji.example", "simrs_user_id": "D-2"}, adm, 201, &doc2)
	wrong := map[string]any{"username": "sari@rs-uji.example", "password": "tebakan-salah"}
	for i := 0; i < 2; i++ {
		code, e = c.do("POST", "/api/v1/auth/login", wrong, nil)
		assert.Equal(t, 401, code)
		assert.Equal(t, "AUTH_INVALID_CREDENTIALS", e.Error.Code)
	}
	code, e = c.do("POST", "/api/v1/auth/login", wrong, nil)
	assert.Equal(t, 429, code)
	assert.Equal(t, "AUTH_ACCOUNT_LOCKED", e.Error.Code)
	code, e = c.do("POST", "/api/v1/auth/login", map[string]any{"username": "sari@rs-uji.example", "password": doc2.TemporaryPassword}, nil)
	assert.Equal(t, 429, code, "kata sandi benar pun ditolak selama terkunci")
	assert.Equal(t, "AUTH_ACCOUNT_LOCKED", e.Error.Code)
	var userList struct {
		Items []struct {
			ID                 uuid.UUID  `json:"id"`
			MustChangePassword bool       `json:"must_change_password"`
			LockedUntil        *time.Time `json:"locked_until"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/users", nil, adm, 200, &userList)
	for _, u := range userList.Items {
		if u.ID == doc2.ID {
			assert.NotNil(t, u.LockedUntil, "admin melihat akun terkunci")
			assert.True(t, u.MustChangePassword)
		} else if u.ID == doc.ID {
			assert.Nil(t, u.LockedUntil)
			assert.False(t, u.MustChangePassword)
		}
	}
	// --- buka kunci tanpa mengubah kata sandi; detail pengguna ---
	c.ok("POST", "/api/v1/admin/users/"+doc2.ID.String()+"/unlock", nil, adm, 200, nil)
	var detail struct {
		ID          uuid.UUID  `json:"id"`
		LockedUntil *time.Time `json:"locked_until"`
	}
	c.ok("GET", "/api/v1/admin/users/"+doc2.ID.String(), nil, adm, 200, &detail)
	assert.Equal(t, doc2.ID, detail.ID)
	assert.Nil(t, detail.LockedUntil)
	code, _ = c.do("GET", "/api/v1/admin/users/"+uuid.NewString(), nil, adm)
	assert.Equal(t, 404, code)
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "sari@rs-uji.example", "password": doc2.TemporaryPassword}, nil, 200, &tok)
	assert.True(t, tok.MustChangePassword, "kata sandi sementara yang sama tetap berlaku setelah kunci dibuka")

	// --- lupa kata sandi: diajukan tanpa login, diputuskan admin RS (atau superadmin lewat pintu platform) ---
	forgot := map[string]any{"username": "sari@rs-uji.example"}
	c.ok("POST", "/api/v1/auth/password-reset-requests", forgot, nil, 202, nil)
	c.ok("POST", "/api/v1/auth/password-reset-requests", forgot, nil, 202, nil) // berulang: tetap satu baris tertunda
	c.ok("POST", "/api/v1/auth/password-reset-requests", map[string]any{"username": "tidak-ada@rs-uji.example"}, nil, 202, nil)
	var requests struct {
		Total int `json:"total"`
		Items []struct {
			ID      uuid.UUID `json:"id"`
			UserID  uuid.UUID `json:"user_id"`
			Status  string    `json:"status"`
			Expired bool      `json:"expired"`
			Note    string    `json:"note"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/users/password-reset-requests", nil, adm, 200, &requests)
	require.Equal(t, 1, requests.Total, "akun tak dikenal dan pengajuan ulang tidak menambah baris")
	assert.Equal(t, doc2.ID, requests.Items[0].UserID)
	assert.Equal(t, "pending", requests.Items[0].Status)
	assert.False(t, requests.Items[0].Expired)
	rid := requests.Items[0].ID.String()
	c.ok("GET", "/api/v1/platform/hospitals/"+hosp.ID.String()+"/users/password-reset-requests", nil, sa, 200, &requests)
	assert.Equal(t, 1, requests.Total, "superadmin melihat permintaan RS itu")
	c.ok("GET", "/api/v1/admin/users/password-reset-requests", nil, sa, 200, &requests)
	assert.Zero(t, requests.Total, "client platform tidak melihat permintaan RS")
	code, e = c.do("POST", "/api/v1/admin/users/password-reset-requests/"+rid+"/approve", nil, sa)
	assert.Equal(t, 404, code, "permintaan RS lain lewat pintu sendiri: 404")
	assert.Equal(t, "USER_RESET_REQUEST_NOT_FOUND", e.Error.Code)
	code, e = c.do("POST", "/api/v1/admin/users/password-reset-requests/"+rid+"/reject", map[string]any{"note": ""}, adm)
	assert.Equal(t, 400, code, "alasan penolakan wajib")
	var approved struct {
		TemporaryPassword string `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users/password-reset-requests/"+rid+"/approve", nil, adm, 200, &approved)
	require.NotEmpty(t, approved.TemporaryPassword)
	code, e = c.do("POST", "/api/v1/admin/users/password-reset-requests/"+rid+"/approve", nil, adm)
	assert.Equal(t, 409, code)
	assert.Equal(t, "USER_RESET_REQUEST_DECIDED", e.Error.Code)
	code, _ = c.do("POST", "/api/v1/auth/login", map[string]any{"username": "sari@rs-uji.example", "password": doc2.TemporaryPassword}, nil)
	assert.Equal(t, 401, code, "kata sandi lama tidak berlaku setelah permintaan disetujui")
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "sari@rs-uji.example", "password": approved.TemporaryPassword}, nil, 200, &tok)
	assert.True(t, tok.MustChangePassword)
	// Permintaan kedua ditolak superadmin lewat pintu platform; riwayat memuat keduanya.
	c.ok("POST", "/api/v1/auth/password-reset-requests", forgot, nil, 202, nil)
	c.ok("GET", "/api/v1/admin/users/password-reset-requests", nil, adm, 200, &requests)
	require.Equal(t, 1, requests.Total)
	rid2 := requests.Items[0].ID.String()
	c.ok("POST", "/api/v1/platform/hospitals/"+hosp.ID.String()+"/users/password-reset-requests/"+rid2+"/reject",
		map[string]any{"note": "identitas pemohon tidak dapat diverifikasi"}, sa, 200, nil)
	c.ok("GET", "/api/v1/admin/users/password-reset-requests?status=all", nil, adm, 200, &requests)
	require.Equal(t, 2, requests.Total)
	c.ok("GET", "/api/v1/admin/users/password-reset-requests?status=rejected", nil, adm, 200, &requests)
	require.Equal(t, 1, requests.Total)
	assert.Equal(t, "identitas pemohon tidak dapat diverifikasi", requests.Items[0].Note)
	// Reset langsung oleh admin menuntaskan permintaan yang masih tertunda.
	c.ok("POST", "/api/v1/auth/password-reset-requests", forgot, nil, 202, nil)

	var reset struct {
		TemporaryPassword string `json:"temporary_password"`
	}
	c.ok("POST", "/api/v1/admin/users/"+doc2.ID.String()+"/reset-password", map[string]any{}, adm, 200, &reset)
	c.ok("GET", "/api/v1/admin/users/password-reset-requests", nil, adm, 200, &requests)
	assert.Zero(t, requests.Total, "tidak ada lagi permintaan tertunda setelah reset langsung")
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "sari@rs-uji.example", "password": reset.TemporaryPassword}, nil, 200, &tok)
	assert.True(t, tok.MustChangePassword, "reset oleh admin membuka kunci dan mewajibkan ganti kata sandi")

	// --- reset oleh admin mematikan token login dokter yang sedang aktif ---
	c.ok("POST", "/api/v1/admin/users/"+doc.ID.String()+"/reset-password", map[string]any{"password": "ResetAdmin-2026"}, adm, 200, nil)
	code, _ = c.do("GET", "/api/v1/me", nil, dr)
	assert.Equal(t, 401, code, "token lama dokter mati setelah kata sandinya direset")

	// --- logout mencabut hanya token yang dipakai ---
	c.ok("POST", "/api/v1/auth/login", map[string]any{"username": "admin@rs-uji.example", "password": "AdminBaru-2026"}, nil, 200, &tok)
	adm2 := bearer(tok.AccessToken)
	c.ok("POST", "/api/v1/auth/logout", nil, adm2, 200, nil)
	code, _ = c.do("GET", "/api/v1/me", nil, adm2)
	assert.Equal(t, 401, code, "token yang di-logout ditolak")
	c.ok("GET", "/api/v1/me", nil, adm, 200, nil)
	code, _ = c.do("POST", "/api/v1/auth/logout", nil, apiKey)
	assert.Equal(t, 403, code, "kunci API tidak punya sesi login")
	var auditLog struct {
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	c.ok("GET", "/api/v1/admin/audit?limit=200", nil, adm, 200, &auditLog)
	seen := map[string]bool{}
	for _, it := range auditLog.Items {
		seen[it.Action] = true
	}
	for _, a := range []string{"auth.login", "auth.login_failed", "auth.account_locked", "auth.logout", "admin.password_reset", "user.password_changed",
		"user.password_reset_requested", "admin.password_reset_rejected", "admin.user_unlocked", "visit.entry_created", "visit.synced",
		"visit.list_viewed", "visit.purged", "admin.role_created", "admin.role_updated", "admin.role_deleted"} {
		assert.True(t, seen[a], "audit memuat %s", a)
	}

	ai.mu.Lock()
	assert.Contains(t, strings.Join(ai.calls, ","), "transcribe,transcribe,analyze")
	ai.mu.Unlock()
	fmt.Println("e2e selesai; panggilan AI:", ai.calls)
}

func waitStatus(t *testing.T, c *client, auth map[string]string, sid, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var s struct {
			Status string `json:"status"`
			Jobs   []struct {
				Kind, Status, ErrorCode string
			} `json:"jobs"`
		}
		c.ok("GET", "/api/v1/sessions/"+sid, nil, auth, 200, &s)
		if s.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %s tidak tercapai; terakhir %s, jobs %+v", want, s.Status, s.Jobs)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func multipartAudio(t *testing.T, files map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for field, name := range files {
		w, err := mw.CreateFormFile(field, name)
		require.NoError(t, err)
		_, _ = w.Write([]byte("RIFF....WAVEfmt fake audio bytes"))
	}
	require.NoError(t, mw.Close())
	return &buf, mw.FormDataContentType()
}
