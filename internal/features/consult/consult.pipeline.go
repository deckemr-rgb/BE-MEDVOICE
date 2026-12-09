package consult

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
)

// Pipeline menjalankan tahap asinkron setelah dokter menekan Selesai: audio -> transkrip (ai-backend) -> analisis
// (ai-backend: ekstraksi, validator, kode, draf SOAP) -> simpan. Tidak pernah menulis ke SIMRS.
//
// Keamanan: pesan galat TIDAK disimpan (bisa memuat isi transkrip); hanya kode.
type Pipeline struct {
	repo Repository
	ai   AI
	cfg  Settings
	log  *slog.Logger
	now  func() time.Time
}

func NewPipeline(repo Repository, ai AI, cfg Settings, log *slog.Logger) *Pipeline {
	if log == nil {
		log = slog.Default()
	}
	return &Pipeline{repo: repo, ai: ai, cfg: cfg, log: log, now: time.Now}
}

// errCode mengembalikan kode galat singkat tanpa isi.
func errCode(err error) string {
	var ae *aiclient.Error
	if errors.As(err, &ae) {
		return "ai_" + ae.Code
	}
	var ap *apperror.Error
	if errors.As(err, &ap) {
		return ap.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}

// logFailure mencatat kegagalan satu tahap. ai-backend yang tidak terjangkau/sibuk adalah gangguan dependensi yang sudah
// terlihat di status job dan halaman Status Sistem: dicatat sebagai peringatan, bukan error (tidak membanjiri pelacak error).
func (p *Pipeline) logFailure(msg string, sessionID uuid.UUID, code string, err error) {
	var ae *aiclient.Error
	if errors.As(err, &ae) || errors.Is(err, context.DeadlineExceeded) {
		p.log.Warn(msg, "session_id", sessionID, "code", code)
		return
	}
	p.log.Error(msg, "session_id", sessionID, "code", code, "error", err)
}

func (p *Pipeline) setJob(ctx context.Context, sessionID uuid.UUID, kind, status, code string) {
	if err := p.repo.SetJob(ctx, sessionID, kind, status, code); err != nil {
		p.log.Error("pipeline: set job", "session_id", sessionID, "kind", kind, "error", err)
	}
}

func (p *Pipeline) failFrom(ctx context.Context, sessionID uuid.UUID, fromKind, reason string) {
	start := 0
	for i, k := range JobKinds {
		if k == fromKind {
			start = i
		}
	}
	for _, k := range JobKinds[start:] {
		p.setJob(ctx, sessionID, k, JobFailed, reason)
	}
}

func (p *Pipeline) finish(ctx context.Context, sessionID, clientID uuid.UUID, status string) {
	if err := p.repo.SetStatus(ctx, sessionID, status); err != nil {
		p.log.Error("pipeline: set status", "session_id", sessionID, "error", err)
	}
	// Webhook 'session.processed'; gagal mengantre tidak boleh menggagalkan pipeline.
	if err := p.repo.EnqueueWebhook(ctx, clientID, sessionID, "session.processed"); err != nil {
		p.log.Error("pipeline: antre webhook", "session_id", sessionID, "error", err)
	}
}

// Run memproses satu sesi yang job stt-nya sudah diklaim (status running).
func (p *Pipeline) Run(ctx context.Context, sessionID, clientID uuid.UUID) {
	transcriptID, segments, err := p.stageSTT(ctx, sessionID, clientID)
	if err != nil {
		code := errCode(err)
		p.logFailure("pipeline: stt gagal", sessionID, code, err)
		p.setJob(ctx, sessionID, "stt", JobFailed, code)
		p.failFrom(ctx, sessionID, "extract", "skipped_prior_failure")
		p.finish(ctx, sessionID, clientID, StatusFailed)
		return
	}
	p.setJob(ctx, sessionID, "stt", JobSucceeded, "")
	if len(segments) == 0 {
		p.failFrom(ctx, sessionID, "extract", "skipped_stt_empty")
		p.finish(ctx, sessionID, clientID, StatusFailed)
		return
	}

	p.setJob(ctx, sessionID, "extract", JobRunning, "")
	res, err := p.ai.Analyze(ctx, aiclient.AnalyzeRequest{Segments: toAISegments(segments)})
	if err != nil {
		code := errCode(err)
		p.logFailure("pipeline: analisis gagal", sessionID, code, err)
		p.setJob(ctx, sessionID, "extract", JobFailed, code)
		p.failFrom(ctx, sessionID, "validate", "skipped_prior_failure")
		p.finish(ctx, sessionID, clientID, StatusFailed)
		return
	}
	a := toAnalysis(res, clientID, sessionID, transcriptID)
	e := auditlog.Actor{Type: auditlog.ActorAI, ClientID: clientID}.Entry("soap.ai_generated")
	if err := p.repo.SaveAnalysis(ctx, a, e); err != nil {
		code := errCode(err)
		p.log.Error("pipeline: simpan analisis gagal", "session_id", sessionID, "code", code, "error", err)
		p.setJob(ctx, sessionID, "extract", JobFailed, code)
		p.failFrom(ctx, sessionID, "validate", "skipped_prior_failure")
		p.finish(ctx, sessionID, clientID, StatusFailed)
		return
	}
	if a.Manual {
		reason := res.ExtractionError
		if reason == "" {
			reason = "llm_json_invalid"
		}
		p.setJob(ctx, sessionID, "extract", JobFailed, reason)
		p.failFrom(ctx, sessionID, "validate", "skipped_extraction_manual")
		p.finish(ctx, sessionID, clientID, StatusFailed)
		return
	}
	p.setJob(ctx, sessionID, "extract", JobSucceeded, "")
	p.setJob(ctx, sessionID, "validate", JobSucceeded, "")
	if res.CodesError != "" {
		p.setJob(ctx, sessionID, "map_codes", JobFailed, res.CodesError) // pemetaan kode tidak menghalangi SOAP
	} else {
		p.setJob(ctx, sessionID, "map_codes", JobSucceeded, "")
	}
	p.setJob(ctx, sessionID, "soap", JobSucceeded, "")
	p.finish(ctx, sessionID, clientID, StatusReview)
}

// stageSTT mentranskripsi setiap kanal audio, menggabungkan segmen berurutan waktu, lalu menghapus audio asli
// (berhasil atau tidak) kecuali KEEP_AUDIO (dev).
func (p *Pipeline) stageSTT(ctx context.Context, sessionID, clientID uuid.UUID) (uuid.UUID, []Segment, error) {
	dir := filepath.Join(p.cfg.AudioDir, sessionID.String())
	var files []string
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		saved, err := p.repo.LatestTranscript(ctx, sessionID)
		if err != nil {
			return uuid.Nil, nil, err
		}
		if saved != nil && saved.PurgedAt == nil && !saved.IsEmpty {
			segments, err := p.repo.Segments(ctx, saved.ID)
			return saved.ID, segments, err
		}
	}
	var merged []Segment
	model, lang := "none", ""
	var sttErr error
	for _, f := range files {
		stem := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		speaker := ChannelSpeaker[stem]
		if speaker == "" {
			speaker = SpeakerUnknown
		}
		res, err := p.ai.Transcribe(ctx, f, aiclient.ModeFull)
		if err != nil {
			sttErr = err
			break
		}
		if res.Model != "" {
			model = res.Model
		}
		if res.Language != "" {
			lang = res.Language
		}
		for _, sg := range res.Segments {
			if strings.TrimSpace(sg.Text) != "" {
				merged = append(merged, Segment{StartMs: sg.StartMs, EndMs: sg.EndMs, Speaker: speaker, Text: strings.TrimSpace(sg.Text), RawText: sg.RawText, AudioReview: sg.AudioReview, AlternateText: sg.AlternateText})
			}
		}
	}
	kept := false
	if _, err := os.Stat(dir); err == nil {
		if p.cfg.KeepAudio { // dev saja: pindahkan, jangan hapus
			keepDir := filepath.Join(p.cfg.AudioDir, "_kept", sessionID.String())
			_ = os.MkdirAll(filepath.Dir(keepDir), 0o750)
			_ = os.RemoveAll(keepDir)
			if err := os.Rename(dir, keepDir); err == nil {
				kept = true
			}
		}
		if !kept {
			_ = os.RemoveAll(dir)
		}
	}
	if sttErr != nil {
		// Transkripsi gagal, tetapi audionya sudah dihapus di atas: penghapusan itu tetap harus tercatat (penanda di sesi
		// dan log audit), sama seperti pada jalur yang berhasil.
		if !kept && len(files) > 0 {
			e := auditlog.System(clientID).Entry("audio.deleted")
			e.After = map[string]any{"files": len(files), "reason": "stt_failed"}
			if err := p.repo.MarkAudioDeleted(ctx, sessionID, e); err != nil {
				p.log.Error("pipeline: catat penghapusan audio", "session_id", sessionID, "error", err)
			}
		}
		return uuid.Nil, nil, sttErr
	}
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].StartMs != merged[j].StartMs {
			return merged[i].StartMs < merged[j].StartMs
		}
		return merged[i].EndMs < merged[j].EndMs
	})
	for i := range merged {
		merged[i].Idx = i
	}
	days := p.cfg.RetentionDays
	if d, err := p.repo.ClientRetentionDays(ctx, clientID); err != nil {
		return uuid.Nil, nil, err
	} else if d != nil {
		days = *d // retensi per RS (Pengaturan > Data & Privasi) atau bawaan server
	}
	action := "audio.deleted"
	if kept {
		action = "audio.kept_dev"
	}
	e := auditlog.System(clientID).Entry(action)
	e.After = map[string]any{"files": len(files)}
	tid, err := p.repo.SaveTranscript(ctx, NewTranscript{ClientID: clientID, SessionID: sessionID, Model: model, Language: lang, Segments: merged,
		PurgeAfter: p.now().Add(time.Duration(days) * 24 * time.Hour), AudioDeleted: !kept}, e)
	if err != nil {
		return uuid.Nil, nil, err
	}
	return tid, merged, nil
}

func toAISegments(segs []Segment) []aiclient.Segment {
	out := make([]aiclient.Segment, len(segs))
	for i, s := range segs {
		out[i] = aiclient.Segment{Idx: s.Idx, StartMs: s.StartMs, EndMs: s.EndMs, Speaker: s.Speaker, Text: s.Text, AudioReview: s.AudioReview}
	}
	return out
}

func toAnalysis(r aiclient.AnalyzeResult, clientID, sessionID, transcriptID uuid.UUID) AnalysisResult {
	a := AnalysisResult{ClientID: clientID, SessionID: sessionID, TranscriptID: transcriptID, Model: r.Model, PromptVersion: r.PromptVersion,
		ParseAttempts: r.Attempts, Manual: r.Manual, Dropped: r.Dropped, LowQuality: r.LowQuality}
	if a.Model == "" {
		a.Model = "unknown"
	}
	if a.PromptVersion == "" {
		a.PromptVersion = "unknown"
	}
	for i, it := range r.Items {
		a.Items = append(a.Items, Item{Seq: i, Field: it.Field, Status: it.Status, Teks: it.Teks, Nama: it.Nama, Dosis: it.Dosis, Evidence: it.Evidence,
			SegmentIdxs: it.SegmentIdxs, StartMs: it.StartMs, EndMs: it.EndMs, Verdict: it.Verdict, Reasons: it.Reasons})
	}
	for _, m := range r.Missed {
		a.Missed = append(a.Missed, Missed{Kind: m.Kind, Mention: m.Mention, SegmentIdx: m.SegmentIdx, StartMs: m.StartMs, EndMs: m.EndMs})
	}
	for _, c := range r.Codes {
		a.Codes = append(a.Codes, NewSuggestion{ItemIndex: c.ItemIndex, System: c.System, SystemVersion: c.SystemVersion, Candidates: c.Candidates,
			SuggestedCode: c.SuggestedCode, SuggestedDisplay: c.SuggestedDisplay, Confidence: c.Confidence, State: c.State, Reason: c.Reason, FinalCode: c.FinalCode})
	}
	for _, s := range r.SOAP {
		a.SOAP = append(a.SOAP, NewSentence{Section: s.Section, Idx: s.Idx, Text: s.Text, EvidenceItemIndexes: s.EvidenceItemIndexes, IsAISuspicion: s.IsAISuspicion, Flagged: s.Flagged})
	}
	return a
}
