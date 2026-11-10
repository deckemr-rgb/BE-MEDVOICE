package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

type repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) Repository {
	return &repository{pool: pool}
}

func nullUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullJSON(m map[string]any) (any, error) {
	if m == nil {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func validIP(ip string) any {
	if net.ParseIP(ip) == nil {
		return nil
	}
	return ip
}

// Record menulis entri pada transaksi pemanggil (db), sehingga ikut commit/rollback bersama perubahannya.
func (r *repository) Record(ctx context.Context, db database.DBTX, e auditlog.Entry) error {
	if db == nil {
		db = r.pool
	}
	before, err := nullJSON(e.Before)
	if err != nil {
		return fmt.Errorf("audit: encode before: %w", err)
	}
	after, err := nullJSON(e.After)
	if err != nil {
		return fmt.Errorf("audit: encode after: %w", err)
	}
	_, err = db.Exec(ctx, `
		INSERT INTO audit.audit_log (client_id, actor_type, actor_id, session_id, action, entity, entity_id, before, after, ip)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::inet)`,
		nullUUID(e.ClientID), e.ActorType, nullStr(e.ActorID), nullUUID(e.SessionID), e.Action, nullStr(e.Entity), nullStr(e.EntityID),
		before, after, validIP(e.IP))
	if err != nil {
		return fmt.Errorf("audit: record: %w", err)
	}
	return nil
}

const rowSelect = `SELECT a.id, a.ts, a.actor_type, COALESCE(a.actor_id, ''), COALESCE(u.display_name, ''), a.action,
	COALESCE(a.entity, ''), COALESCE(a.entity_id, ''), COALESCE(host(a.ip), ''), a.after, COALESCE(a.session_id, '00000000-0000-0000-0000-000000000000')
	FROM audit.audit_log a
	LEFT JOIN account.users u ON u.id::text = a.actor_id AND u.client_id = a.client_id`

func scanRow(row pgx.CollectableRow) (Row, error) {
	var r Row
	var after []byte
	if err := row.Scan(&r.ID, &r.At, &r.ActorType, &r.ActorID, &r.ActorName, &r.Action, &r.Entity, &r.EntityID, &r.IP, &after, &r.SessionID); err != nil {
		return Row{}, err
	}
	if len(after) > 0 {
		_ = json.Unmarshal(after, &r.After) // bukan objek -> nil; isinya hanya metadata tampilan
	}
	return r, nil
}

func (r *repository) ListBySession(ctx context.Context, sc SessionScope) ([]Row, error) {
	if sc.TokenSID != uuid.Nil && sc.TokenSID != sc.SessionID {
		return nil, ErrSessionNotFound
	}
	// Membaca consult.session lewat SQL (bukan impor fitur): sesi harus milik RS ini, dan milik pengguna bila login pengguna.
	var ok bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM consult.session WHERE id = $1 AND client_id = $2 AND ($3::uuid IS NULL OR user_id = $3))`,
		sc.SessionID, sc.ClientID, nullUUID(sc.UserID)).Scan(&ok); err != nil {
		return nil, fmt.Errorf("audit: cek sesi: %w", err)
	}
	if !ok {
		return nil, ErrSessionNotFound
	}
	rows, err := r.pool.Query(ctx, rowSelect+` WHERE a.session_id = $1 ORDER BY a.id`, sc.SessionID)
	if err != nil {
		return nil, fmt.Errorf("audit: list sesi: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRow)
	if err != nil {
		return nil, fmt.Errorf("audit: scan: %w", err)
	}
	return out, nil
}

func (r *repository) List(ctx context.Context, q Query) (int64, []Row, error) {
	where := []string{"a.client_id = $1"}
	args := []any{q.ClientID}
	if q.Group != "" {
		pats, ok := Groups[q.Group]
		if !ok {
			return 0, nil, ErrGroupInvalid
		}
		var ors []string
		for _, p := range pats {
			args = append(args, p)
			ors = append(ors, fmt.Sprintf("a.action LIKE $%d", len(args)))
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	if s := strings.TrimSpace(q.Q); s != "" {
		args = append(args, "%"+s+"%")
		n := len(args)
		where = append(where, fmt.Sprintf("(a.action ILIKE $%d OR COALESCE(u.display_name,'') ILIKE $%d OR COALESCE(a.actor_id,'') ILIKE $%d OR COALESCE(host(a.ip),'') ILIKE $%d)", n, n, n, n))
	}
	w := strings.Join(where, " AND ")
	join := `FROM audit.audit_log a LEFT JOIN account.users u ON u.id::text = a.actor_id AND u.client_id = a.client_id`
	var total int64
	if err := r.pool.QueryRow(ctx, "SELECT count(*) "+join+" WHERE "+w, args...).Scan(&total); err != nil {
		return 0, nil, fmt.Errorf("audit: hitung: %w", err)
	}
	args = append(args, q.Limit, q.Offset)
	rows, err := r.pool.Query(ctx, fmt.Sprintf("%s WHERE %s ORDER BY a.id DESC LIMIT $%d OFFSET $%d", rowSelect, w, len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, fmt.Errorf("audit: list: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRow)
	if err != nil {
		return 0, nil, fmt.Errorf("audit: scan: %w", err)
	}
	return total, out, nil
}

func (r *repository) WebhookLog(ctx context.Context, clientID uuid.UUID, limit int) ([]Row, error) {
	rows, err := r.pool.Query(ctx, rowSelect+` WHERE a.client_id = $1 AND a.action LIKE 'webhook.%' ORDER BY a.id DESC LIMIT $2`, clientID, limit)
	if err != nil {
		return nil, fmt.Errorf("audit: webhook log: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRow)
	if err != nil {
		return nil, fmt.Errorf("audit: scan: %w", err)
	}
	return out, nil
}
