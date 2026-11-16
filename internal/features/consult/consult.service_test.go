package consult

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/simrs"
	"medvoice-server/internal/pkg/simrs/simrstest"
)

// fakeRepo: hanya metode yang dibutuhkan test; sisanya panic bila terpanggil (embedding nil).
type fakeRepo struct {
	Repository
	sessions map[uuid.UUID]Session
	latest   *SOAPNote
	saved    []Sentence
	approved []uuid.UUID
	webhooks []string
	audits   []auditlog.Entry
	monthly  int
}

func (f *fakeRepo) GetSession(_ context.Context, sc Scope, id uuid.UUID) (Session, error) {
	if sc.TokenSID != uuid.Nil && sc.TokenSID != id {
		return Session{}, ErrSessionNotFound
	}
	s, ok := f.sessions[id]
	if !ok || s.ClientID != sc.ClientID || (sc.UserID != uuid.Nil && s.UserID != sc.UserID) {
		return Session{}, ErrSessionNotFound
	}
	return s, nil
}

func (f *fakeRepo) CreateSession(_ context.Context, s *Session, _ Consent, e auditlog.Entry) error {
	s.ID, s.Status = uuid.New(), StatusRecording
	f.sessions[s.ID] = *s
	f.audits = append(f.audits, e)
	return nil
}

func (f *fakeRepo) CountSessionsThisMonth(context.Context, uuid.UUID) (int, error) {
	return f.monthly, nil
}
func (f *fakeRepo) LatestSOAP(context.Context, uuid.UUID) (*SOAPNote, error) { return f.latest, nil }
func (f *fakeRepo) SaveSOAP(_ context.Context, _, _, _ uuid.UUID, sentences []Sentence, e auditlog.Entry) (SOAPNote, error) {
	f.saved = sentences
	f.audits = append(f.audits, e)
	n := SOAPNote{ID: uuid.New(), Version: 2, Source: "dokter", Sentences: sentences}
	for i := range n.Sentences {
		n.Sentences[i].ID = uuid.New()
	}
	f.latest = &n
	return n, nil
}
func (f *fakeRepo) Approve(_ context.Context, _, soapID, _ uuid.UUID, e auditlog.Entry) error {
	f.approved = append(f.approved, soapID)
	f.audits = append(f.audits, e)
	return nil
}
func (f *fakeRepo) EnqueueWebhook(_ context.Context, _, _ uuid.UUID, event string) error {
	f.webhooks = append(f.webhooks, event)
	return nil
}

type fakeUsers struct{}

func (fakeUsers) UpsertSimrsUser(context.Context, uuid.UUID, string, string) (uuid.UUID, error) {
	return uuid.New(), nil
}

type fakeTokens struct{}

func (fakeTokens) IssueWidgetToken(uuid.UUID, uuid.UUID, uuid.UUID) (string, time.Duration, error) {
	return "tok", time.Hour, nil
}

type fakeAI struct{ AI }

func newSvc(repo *fakeRepo) Service {
	return NewService(Deps{Repo: repo, AI: fakeAI{}, Adapters: simrs.NewRegistry(simrstest.NewMock()), Users: fakeUsers{}, Tokens: fakeTokens{},
		Settings: Settings{AudioDir: "./.local/test-audio", MaxAudioBytes: 1 << 20, RetentionDays: 30, Location: time.UTC}})
}

func doctor() middleware.Principal {
	return middleware.Principal{Kind: middleware.KindUser, ClientID: uuid.New(), UserID: uuid.New(), Role: middleware.RoleDoctor, SimrsUserID: "D-1", Adapter: "mock"}
}

func TestCreateRules(t *testing.T) {
	repo := &fakeRepo{sessions: map[uuid.UUID]Session{}}
	svc := newSvc(repo)
	ctx := context.Background()
	p := doctor()
	ok := CreateSessionRequest{NoRawat: "2026/01/01/0001", Consent: ConsentRequest{Given: true, RecordedBy: "perawat"}}

	_, err := svc.Create(ctx, p, CreateSessionRequest{NoRawat: "x", Consent: ConsentRequest{Given: false, RecordedBy: "perawat"}})
	assert.ErrorIs(t, err, ErrConsentRequired)

	scoped := p
	scoped.SessionScope = uuid.New()
	_, err = svc.Create(ctx, scoped, ok)
	assert.ErrorIs(t, err, ErrScopedCannotCreate)

	key := middleware.Principal{Kind: middleware.KindAPIKey, ClientID: p.ClientID, Adapter: "mock"}
	_, err = svc.Create(ctx, key, ok)
	assert.ErrorIs(t, err, ErrDoctorRequired, "kunci API wajib menyebut dokter")

	quota := 1
	limited := p
	limited.MonthlyQuota = &quota
	repo.monthly = 1
	_, err = svc.Create(ctx, limited, ok)
	assert.ErrorIs(t, err, ErrMonthlyQuotaExceeded)

	repo.monthly = 0
	out, err := svc.Create(ctx, p, ok)
	require.NoError(t, err)
	assert.Equal(t, StatusRecording, out.Status)
	assert.Equal(t, p.UserID, repo.sessions[out.ID].UserID)
	require.Len(t, repo.audits, 1)
	assert.Equal(t, "session.create", repo.audits[0].Action)
	assert.Equal(t, auditlog.ActorUser, repo.audits[0].ActorType)

	keyReq := ok
	keyReq.Doctor = &DoctorRef{SimrsUserID: "D-9", DisplayName: "dr. Sembilan"}
	_, err = svc.Create(ctx, key, keyReq)
	require.NoError(t, err)
	assert.Equal(t, auditlog.ActorAPIClient, repo.audits[1].ActorType)
}

func TestSessionVisibility(t *testing.T) {
	repo := &fakeRepo{sessions: map[uuid.UUID]Session{}}
	svc := newSvc(repo)
	ctx := context.Background()
	p := doctor()
	sid := uuid.New()
	repo.sessions[sid] = Session{ID: sid, ClientID: p.ClientID, UserID: p.UserID, Status: StatusReview}

	other := doctor()
	other.ClientID = p.ClientID
	_, err := svc.Approve(ctx, other, sid, ApproveRequest{})
	assert.ErrorIs(t, err, ErrSessionNotFound, "dokter lain tidak melihat sesi ini")

	widget := p
	widget.SessionScope = uuid.New()
	_, err = svc.Approve(ctx, widget, sid, ApproveRequest{})
	assert.ErrorIs(t, err, ErrSessionNotFound, "token widget sesi lain")
}

func aiNote() *SOAPNote {
	idS, idA := uuid.New(), uuid.New()
	return &SOAPNote{ID: uuid.New(), Version: 1, Source: "ai", Sentences: []Sentence{
		{ID: idS, Section: "S", Idx: 0, Text: "Keluhan utama (dilaporkan pasien): demam 3 hari", Origin: "ai", EvidenceItemIDs: []uuid.UUID{uuid.New()}},
		{ID: uuid.New(), Section: "O", Idx: 0, Text: EmptyText, Origin: "ai"},
		{ID: idA, Section: "A", Idx: 0, Text: "hipertensi", Origin: "ai", Flagged: true},
		{ID: uuid.New(), Section: "P", Idx: 0, Text: EmptyText, Origin: "ai"},
	}}
}

func TestSaveSOAPTracksOrigin(t *testing.T) {
	repo := &fakeRepo{sessions: map[uuid.UUID]Session{}, latest: aiNote()}
	svc := newSvc(repo)
	ctx := context.Background()
	p := doctor()
	sid := uuid.New()
	repo.sessions[sid] = Session{ID: sid, ClientID: p.ClientID, UserID: p.UserID, Status: StatusReview}
	prev := repo.latest.Sentences

	out, err := svc.SaveSOAP(ctx, p, sid, SOAPRequest{Sentences: []SentenceRequest{
		{ID: prev[0].ID.String(), Section: "S", Text: prev[0].Text},          // dipertahankan
		{ID: prev[2].ID.String(), Section: "A", Text: "hipertensi esensial"}, // disunting
		{Section: "P", Text: "amlodipine 5 mg sekali sehari"},                // baru
		{Section: "P", Text: "   "},                                          // kosong diabaikan
	}})
	require.NoError(t, err)
	assert.Equal(t, "dokter", out.Source)
	require.Len(t, repo.saved, 4, "S, O (kosong), A, P")
	byKey := map[string]Sentence{}
	for _, s := range repo.saved {
		byKey[s.Section] = s
	}
	assert.Equal(t, "ai", byKey["S"].Origin)
	assert.Equal(t, prev[0].EvidenceItemIDs, byKey["S"].EvidenceItemIDs, "bukti ikut dipertahankan")
	assert.Equal(t, "dokter_edit", byKey["A"].Origin)
	require.NotNil(t, byKey["A"].AIText)
	assert.Equal(t, "hipertensi", *byKey["A"].AIText, "teks asli AI tersimpan")
	assert.False(t, byKey["A"].Flagged, "kalimat yang disunting tidak lagi bertanda")
	assert.Equal(t, "dokter_baru", byKey["P"].Origin)
	assert.Equal(t, EmptyText, byKey["O"].Text)
	last := repo.audits[len(repo.audits)-1]
	assert.Equal(t, "soap.edit", last.Action)
	assert.Equal(t, map[string]any{"unchanged": 1, "edited": 1, "new": 1, "deleted": 0}, last.After)

	repo.sessions[sid] = Session{ID: sid, ClientID: p.ClientID, UserID: p.UserID, Status: StatusApproved}
	_, err = svc.SaveSOAP(ctx, p, sid, SOAPRequest{})
	assert.ErrorIs(t, err, ErrNotEditable)
}

func TestApproveRules(t *testing.T) {
	repo := &fakeRepo{sessions: map[uuid.UUID]Session{}, latest: aiNote()}
	svc := newSvc(repo)
	ctx := context.Background()
	p := doctor()
	sid := uuid.New()
	repo.sessions[sid] = Session{ID: sid, ClientID: p.ClientID, UserID: p.UserID, Status: StatusReview}

	_, err := svc.Approve(ctx, p, sid, ApproveRequest{SOAPID: uuid.NewString()})
	assert.ErrorIs(t, err, ErrNotLatestVersion)
	_, err = svc.Approve(ctx, p, sid, ApproveRequest{SOAPID: repo.latest.ID.String()})
	assert.ErrorIs(t, err, ErrDoctorVersionRequired, "versi AI murni tidak bisa disetujui")

	// Versi dokter kosong.
	repo.latest = &SOAPNote{ID: uuid.New(), Source: "dokter", Sentences: []Sentence{{Section: "S", Text: EmptyText}}}
	_, err = svc.Approve(ctx, p, sid, ApproveRequest{SOAPID: repo.latest.ID.String()})
	assert.ErrorIs(t, err, ErrSOAPEmpty)

	// Versi dokter dengan kalimat bertanda.
	repo.latest = &SOAPNote{ID: uuid.New(), Source: "dokter", Sentences: []Sentence{{Section: "A", Text: "hipertensi", Flagged: true}}}
	_, err = svc.Approve(ctx, p, sid, ApproveRequest{SOAPID: repo.latest.ID.String()})
	assert.ErrorIs(t, err, ErrFlaggedNotAcked)
	out, err := svc.Approve(ctx, p, sid, ApproveRequest{SOAPID: repo.latest.ID.String(), AcknowledgeFlagged: true})
	require.NoError(t, err)
	assert.Equal(t, StatusApproved, out.Status)
	assert.Equal(t, []uuid.UUID{repo.latest.ID}, repo.approved)
	assert.Equal(t, []string{"session.approved"}, repo.webhooks)
}

func TestWidgetTokenOnlyForAPIKey(t *testing.T) {
	repo := &fakeRepo{sessions: map[uuid.UUID]Session{}}
	svc := newSvc(repo)
	p := doctor()
	_, err := svc.WidgetToken(context.Background(), p, uuid.New())
	assert.ErrorIs(t, err, ErrAPIKeyRequired)
}

func TestToAnalysisMapsIndexes(t *testing.T) {
	conf := 0.9
	res := aiclient.AnalyzeResult{Model: "m", PromptVersion: "v", Attempts: 1,
		Items: []aiclient.Item{{Field: "diagnosis", Status: "dinyatakan_dokter", Teks: "hipertensi", Verdict: "diterima"}},
		Codes: []aiclient.CodeSuggestion{{ItemIndex: 0, System: "ICD10", SuggestedCode: "I10", State: "terisi", Confidence: &conf, FinalCode: "I10"}},
		SOAP:  []aiclient.SOAPSentence{{Section: "A", Text: "hipertensi", EvidenceItemIndexes: []int{0}}}}
	a := toAnalysis(res, uuid.New(), uuid.New(), uuid.New())
	require.Len(t, a.Items, 1)
	assert.Equal(t, 0, a.Items[0].Seq)
	assert.Equal(t, 0, a.Codes[0].ItemIndex)
	assert.Equal(t, []int{0}, a.SOAP[0].EvidenceItemIndexes)
}

func TestKnownCodeSkipsTerminologyLookup(t *testing.T) {
	sug := CodeSuggestion{System: "ICD10", SuggestedCode: "K30", SuggestedDisplay: "Functional dyspepsia",
		Candidates: []Candidate{{Code: "K30", Display: "Functional dyspepsia"}, {Code: "K29.7", Display: "Gastritis, unspecified"}}}
	d, ok := knownCode(sug, "K30")
	require.True(t, ok)
	require.Equal(t, "Functional dyspepsia", d)
	d, ok = knownCode(sug, "K29.7")
	require.True(t, ok)
	require.Equal(t, "Gastritis, unspecified", d)
	_, ok = knownCode(sug, "J06.9") // di luar saran: tetap harus diperiksa ke terminologi
	require.False(t, ok)
}
