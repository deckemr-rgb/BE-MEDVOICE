// Package audit menyimpan dan membaca audit log (tabel audit.audit_log, append-only). Penulisan dari fitur lain
// masuk lewat auditlog.Recorder yang dipenuhi Repository di sini.
package audit

import (
	"context"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
)

// Kelompok aksi untuk filter halaman admin.
var Groups = map[string][]string{
	"login":  {"auth.%"},
	"klinis": {"session.%", "soap.%", "review.%", "audio.%", "code.%", "transcript.%", "visit.%"},
	"simrs":  {"simrs.%", "webhook.%"},
	"admin":  {"admin.%", "platform.%", "user.%"},
}

// Row adalah satu baris mentah dari repository.
type Row struct {
	ID        int64
	At        time.Time
	ActorType string
	ActorID   string
	ActorName string // nama tampil pengguna bila actor_id adalah pengguna RS ini
	Action    string
	Entity    string
	EntityID  string
	IP        string
	After     map[string]any
	SessionID uuid.UUID
}

// Query untuk daftar audit admin RS.
type Query struct {
	ClientID uuid.UUID
	Group    string
	Q        string
	Limit    int
	Offset   int
}

// SessionScope menentukan siapa yang boleh membaca audit sebuah sesi: RS pemilik, dan bila pengguna, hanya sesinya sendiri.
type SessionScope struct {
	SessionID uuid.UUID
	ClientID  uuid.UUID
	UserID    uuid.UUID // uuid.Nil = kunci API (semua sesi RS)
	TokenSID  uuid.UUID // token widget: hanya sesi ini
}

type Repository interface {
	auditlog.Recorder
	// ListBySession mengembalikan ErrSessionNotFound bila sesi tak terlihat oleh scope (tidak membocorkan keberadaannya).
	ListBySession(ctx context.Context, sc SessionScope) ([]Row, error)
	List(ctx context.Context, q Query) (total int64, rows []Row, err error)
	WebhookLog(ctx context.Context, clientID uuid.UUID, limit int) ([]Row, error)
}

type Service interface {
	BySession(ctx context.Context, sc SessionScope) ([]SessionEntryResponse, error)
	List(ctx context.Context, q Query) (int64, []ItemResponse, error)
	CSV(ctx context.Context, q Query, by auditlog.Actor) ([]byte, int, error)
	WebhookLog(ctx context.Context, clientID uuid.UUID, limit int) ([]WebhookLogItem, error)
}

var (
	ErrSessionNotFound = apperror.NotFound("SESSION_NOT_FOUND", "sesi tidak ditemukan")
	ErrGroupInvalid    = apperror.Invalid("AUDIT_GROUP_INVALID", "kelompok audit tidak dikenal")
)
