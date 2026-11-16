package consult

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/auditlog"
)

// pipeRepo mencatat apa yang ditulis pipeline; metode lain panic bila terpanggil (embedding nil).
type pipeRepo struct {
	Repository
	jobs         map[string]string
	status       string
	audioDeleted []auditlog.Entry
	transcripts  int
}

func (r *pipeRepo) SetJob(_ context.Context, _ uuid.UUID, kind, status, _ string) error {
	r.jobs[kind] = status
	return nil
}
func (r *pipeRepo) SetStatus(_ context.Context, _ uuid.UUID, status string) error {
	r.status = status
	return nil
}
func (r *pipeRepo) EnqueueWebhook(context.Context, uuid.UUID, uuid.UUID, string) error { return nil }
func (r *pipeRepo) MarkAudioDeleted(_ context.Context, _ uuid.UUID, e auditlog.Entry) error {
	r.audioDeleted = append(r.audioDeleted, e)
	return nil
}
func (r *pipeRepo) SaveTranscript(context.Context, NewTranscript, auditlog.Entry) (uuid.UUID, error) {
	r.transcripts++
	return uuid.New(), nil
}

// downAI: ai-backend tidak terjangkau.
type downAI struct{ AI }

func (downAI) Transcribe(context.Context, string, aiclient.Mode) (aiclient.TranscribeResult, error) {
	return aiclient.TranscribeResult{}, &aiclient.Error{Code: "connect"}
}

// Transkripsi gagal (ai-backend mati): sesi menjadi failed supaya dokter bisa mengisi manual, audio tetap dihapus,
// dan penghapusan itu tercatat walau tidak ada transkrip yang tersimpan.
func TestPipelineSTTFailureDeletesAndRecordsAudio(t *testing.T) {
	dir := t.TempDir()
	sid, cid := uuid.New(), uuid.New()
	audio := filepath.Join(dir, sid.String())
	require.NoError(t, os.MkdirAll(audio, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(audio, "mixed.webm"), []byte("bukan audio sungguhan"), 0o600))

	repo := &pipeRepo{jobs: map[string]string{}}
	NewPipeline(repo, downAI{}, Settings{AudioDir: dir, RetentionDays: 30}, nil).Run(context.Background(), sid, cid)

	assert.Equal(t, StatusFailed, repo.status)
	for _, k := range JobKinds {
		assert.Equal(t, JobFailed, repo.jobs[k], k)
	}
	_, err := os.Stat(audio)
	assert.True(t, os.IsNotExist(err), "audio dihapus walau transkripsi gagal")
	assert.Zero(t, repo.transcripts)
	require.Len(t, repo.audioDeleted, 1, "penghapusan audio harus tercatat")
	e := repo.audioDeleted[0]
	assert.Equal(t, "audio.deleted", e.Action)
	assert.Equal(t, cid, e.ClientID)
	assert.Equal(t, map[string]any{"files": 1, "reason": "stt_failed"}, e.After, "audit hanya metadata")
}

// Mode KEEP_AUDIO (dev): audio dipindahkan, bukan dihapus, jadi tidak boleh dicatat sebagai terhapus.
func TestPipelineSTTFailureKeepAudio(t *testing.T) {
	dir := t.TempDir()
	sid := uuid.New()
	audio := filepath.Join(dir, sid.String())
	require.NoError(t, os.MkdirAll(audio, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(audio, "mixed.webm"), []byte("x"), 0o600))

	repo := &pipeRepo{jobs: map[string]string{}}
	NewPipeline(repo, downAI{}, Settings{AudioDir: dir, KeepAudio: true}, nil).Run(context.Background(), sid, uuid.New())

	assert.Equal(t, StatusFailed, repo.status)
	assert.Empty(t, repo.audioDeleted)
	_, err := os.Stat(filepath.Join(dir, "_kept", sid.String(), "mixed.webm"))
	assert.NoError(t, err, "audio disimpan di _kept")
}
