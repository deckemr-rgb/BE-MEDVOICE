// Package auditlog adalah kontrak pencatatan audit lintas fitur. Penyimpanannya (tabel audit.audit_log, append-only)
// dan API bacanya ada di internal/features/audit; fitur lain hanya memegang Recorder.
//
// Isi Before/After HANYA metadata (id, versi, jumlah, status). JANGAN pernah memuat isi transkrip, SOAP, kata sandi,
// kunci, atau data pasien.
package auditlog

import (
	"context"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/database"
)

// Jenis pelaku.
const (
	ActorUser      = "user"       // pengguna yang login (dokter/admin/superadmin)
	ActorAPIClient = "api_client" // server RS lewat kunci API
	ActorSystem    = "system"     // proses otomatis (worker, CLI)
	ActorAI        = "ai"         // keluaran model
)

// Entry adalah satu catatan audit. uuid.Nil pada ClientID/SessionID berarti NULL.
type Entry struct {
	ClientID  uuid.UUID
	ActorType string
	ActorID   string
	SessionID uuid.UUID
	Action    string // mis. "session.create", "soap.approve"
	Entity    string // mis. "soap_note"
	EntityID  string
	Before    map[string]any
	After     map[string]any
	IP        string
}

// Actor adalah pelaku + konteks yang dibawa dari principal request ke service.
type Actor struct {
	Type     string
	ID       string
	ClientID uuid.UUID
	IP       string
}

// Entry membentuk Entry dengan pelaku ini.
func (a Actor) Entry(action string) Entry {
	return Entry{ClientID: a.ClientID, ActorType: a.Type, ActorID: a.ID, Action: action, IP: a.IP}
}

// System: pelaku otomatis pada RS tertentu.
func System(clientID uuid.UUID) Actor {
	return Actor{Type: ActorSystem, ClientID: clientID}
}

// Recorder menulis entri. db adalah transaksi pemanggil agar catatan ikut commit/rollback bersama perubahannya.
type Recorder interface {
	Record(ctx context.Context, db database.DBTX, e Entry) error
}

// Noop untuk test.
type Noop struct{}

func (Noop) Record(context.Context, database.DBTX, Entry) error { return nil }
