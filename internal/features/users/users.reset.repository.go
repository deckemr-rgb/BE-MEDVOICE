package users

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
)

// CreateResetRequest membuat permintaan tertunda. Bila sudah ada yang tertunda: yang masih segar dibiarkan (false),
// yang sudah kedaluwarsa (diajukan sebelum expiredBefore) disegarkan waktunya (true).
func (r *repository) CreateResetRequest(ctx context.Context, userID uuid.UUID, now, expiredBefore time.Time) (bool, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `INSERT INTO account.password_reset_request AS q (user_id, requested_at) VALUES ($1, $2)
		ON CONFLICT (user_id) WHERE status = 'pending' DO UPDATE SET requested_at = EXCLUDED.requested_at
		WHERE q.requested_at < $3 RETURNING q.id`, userID, now, expiredBefore).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("users: buat permintaan reset: %w", err)
	}
	return true, nil
}

const resetSelect = `SELECT q.id, q.user_id, u.display_name, u.username, COALESCE(u.email, ''), COALESCE(u.nip, ''), u.role,
	q.status, q.requested_at, q.decided_at, COALESCE(d.display_name, ''), COALESCE(q.decision_note, '')
	FROM account.password_reset_request q JOIN account.users u ON u.id = q.user_id LEFT JOIN account.users d ON d.id = q.decided_by`

func scanReset(row pgx.Row) (ResetEntry, error) {
	var q ResetEntry
	err := row.Scan(&q.ID, &q.UserID, &q.DisplayName, &q.Username, &q.Email, &q.NIP, &q.Role, &q.Status, &q.RequestedAt,
		&q.DecidedAt, &q.DecidedByName, &q.Note)
	return q, err
}

// ListResetRequests: status kosong = semua. Yang tertunda diurutkan dari yang terlama, lalu riwayat terbaru (maks 200).
func (r *repository) ListResetRequests(ctx context.Context, clientID uuid.UUID, status string) ([]ResetEntry, error) {
	rows, err := r.pool.Query(ctx, resetSelect+` WHERE u.client_id = $1 AND ($2 = '' OR q.status = $2)
		ORDER BY (q.status = 'pending') DESC, CASE WHEN q.status = 'pending' THEN q.requested_at END ASC, q.decided_at DESC LIMIT 200`, clientID, status)
	if err != nil {
		return nil, fmt.Errorf("users: daftar permintaan reset: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResetEntry, error) { return scanReset(row) })
	if err != nil {
		return nil, fmt.Errorf("users: scan permintaan reset: %w", err)
	}
	return out, nil
}

// DecideResetRequest memutuskan satu permintaan tertunda milik RS clientID dalam satu transaksi: baris dikunci, kata
// sandi dipasang (bila disetujui), keputusan dicatat, lalu record dipanggil dengan transaksi yang sama untuk audit.
func (r *repository) DecideResetRequest(ctx context.Context, clientID, id uuid.UUID, d ResetDecision,
	record func(db database.DBTX, q ResetEntry) error) (ResetEntry, error) {
	var out ResetEntry
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		var locked uuid.UUID
		err := tx.QueryRow(ctx, `SELECT q.id FROM account.password_reset_request q JOIN account.users u ON u.id = q.user_id
			WHERE q.id = $1 AND u.client_id = $2 FOR UPDATE OF q`, id, clientID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrResetRequestNotFound // permintaan RS lain pun 404 (tidak membocorkan)
		}
		if err != nil {
			return fmt.Errorf("users: kunci permintaan reset: %w", err)
		}
		q, err := scanReset(tx.QueryRow(ctx, resetSelect+` WHERE q.id = $1`, id))
		if err != nil {
			return fmt.Errorf("users: baca permintaan reset: %w", err)
		}
		if q.Status != ResetStatusPending {
			return ErrResetRequestDecided
		}
		status := ResetStatusRejected
		var note any = d.Note
		if d.Approve {
			if q.RequestedAt.Before(d.NotBefore) {
				return ErrResetRequestExpired
			}
			if q.UserID == d.By {
				return ErrUseProfile
			}
			status, note = ResetStatusApproved, nil
			if _, err := tx.Exec(ctx, `UPDATE account.users SET password_hash = $2, must_change_password = true,
				token_version = token_version + 1, failed_logins = 0, locked_until = NULL WHERE id = $1`, q.UserID, d.PasswordHash); err != nil {
				return fmt.Errorf("users: set password: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE account.password_reset_request SET status = $2, decided_at = $3, decided_by = $4, decision_note = $5
			WHERE id = $1`, id, status, d.Now, d.By, note); err != nil {
			return fmt.Errorf("users: putuskan permintaan reset: %w", err)
		}
		q.Status, q.DecidedAt = status, &d.Now
		out = q
		return record(tx, q)
	})
	return out, err
}

// ClosePendingReset menandai permintaan tertunda pengguna sebagai disetujui (admin mereset kata sandinya secara langsung).
func (r *repository) ClosePendingReset(ctx context.Context, userID, by uuid.UUID, now time.Time) error {
	if _, err := r.pool.Exec(ctx, `UPDATE account.password_reset_request SET status = 'approved', decided_at = $3, decided_by = $2
		WHERE user_id = $1 AND status = 'pending'`, userID, by, now); err != nil {
		return fmt.Errorf("users: tutup permintaan reset: %w", err)
	}
	return nil
}

func (r *repository) Unlock(ctx context.Context, clientID, id uuid.UUID) error {
	tag, err := r.pool.Exec(ctx, `UPDATE account.users SET failed_logins = 0, locked_until = NULL WHERE id = $1 AND client_id = $2`, id, clientID)
	if err != nil {
		return fmt.Errorf("users: buka kunci: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return identity.ErrUserNotFound
	}
	return nil
}
