package users

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
)

type repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) Repository {
	return &repository{pool: pool}
}

const accountCols = `SELECT u.id, u.client_id, u.username, COALESCE(u.email, ''), COALESCE(u.nip, ''), u.simrs_user_id, u.display_name,
	u.role, COALESCE(u.title, ''), COALESCE(u.password_hash, ''), u.active, u.last_login_at, u.created_at,
	u.token_version, u.must_change_password, u.failed_logins, u.locked_until`

const accountSelect = accountCols + ` FROM account.users u`

func scanAccount(row pgx.Row) (identity.Account, error) {
	var a identity.Account
	err := row.Scan(&a.ID, &a.ClientID, &a.Username, &a.Email, &a.NIP, &a.SimrsUserID, &a.DisplayName, &a.Role, &a.Title,
		&a.PasswordHash, &a.Active, &a.LastLoginAt, &a.CreatedAt, &a.TokenVersion, &a.MustChangePassword, &a.FailedLogins, &a.LockedUntil)
	return a, err
}

func (r *repository) FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error) {
	var cn any
	if clientName != "" {
		cn = clientName
	}
	rows, err := r.pool.Query(ctx, accountSelect+` JOIN tenant.client c ON c.id = u.client_id
		WHERE u.active AND c.active AND ($2::text IS NULL OR c.name = $2)
		  AND (lower(u.email) = lower($1) OR u.nip = $1 OR u.username = $1) LIMIT 2`, ident, cn)
	if err != nil {
		return nil, fmt.Errorf("users: cari login: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identity.Account, error) { return scanAccount(row) })
	if err != nil {
		return nil, fmt.Errorf("users: scan: %w", err)
	}
	return out, nil
}

func (r *repository) Get(ctx context.Context, id uuid.UUID) (identity.Account, error) {
	a, err := scanAccount(r.pool.QueryRow(ctx, accountSelect+` WHERE u.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Account{}, identity.ErrUserNotFound
	}
	if err != nil {
		return identity.Account{}, fmt.Errorf("users: get: %w", err)
	}
	return a, nil
}

func (r *repository) GetForToken(ctx context.Context, id, jti uuid.UUID) (identity.Account, bool, error) {
	var a identity.Account
	var revoked bool
	err := r.pool.QueryRow(ctx, accountCols+`, EXISTS (SELECT 1 FROM account.revoked_token t WHERE t.jti = $2)
		FROM account.users u WHERE u.id = $1`, id, jti).Scan(&a.ID, &a.ClientID, &a.Username, &a.Email, &a.NIP, &a.SimrsUserID,
		&a.DisplayName, &a.Role, &a.Title, &a.PasswordHash, &a.Active, &a.LastLoginAt, &a.CreatedAt, &a.TokenVersion,
		&a.MustChangePassword, &a.FailedLogins, &a.LockedUntil, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Account{}, false, identity.ErrUserNotFound
	}
	if err != nil {
		return identity.Account{}, false, fmt.Errorf("users: get untuk token: %w", err)
	}
	return a, revoked, nil
}

func (r *repository) GetInClient(ctx context.Context, clientID, id uuid.UUID) (identity.Account, error) {
	a, err := scanAccount(r.pool.QueryRow(ctx, accountSelect+` WHERE u.id = $1 AND u.client_id = $2`, id, clientID))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Account{}, identity.ErrUserNotFound // pengguna RS lain pun 404 (tidak membocorkan)
	}
	if err != nil {
		return identity.Account{}, fmt.Errorf("users: get: %w", err)
	}
	return a, nil
}

func (r *repository) List(ctx context.Context, clientID uuid.UUID) ([]identity.Account, error) {
	rows, err := r.pool.Query(ctx, accountSelect+` WHERE u.client_id = $1 ORDER BY u.active DESC, lower(u.display_name)`, clientID)
	if err != nil {
		return nil, fmt.Errorf("users: list: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identity.Account, error) { return scanAccount(row) })
	if err != nil {
		return nil, fmt.Errorf("users: scan: %w", err)
	}
	return out, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mapWriteErr(err error) error {
	switch database.UniqueViolationName(err) {
	case "users_email_uq":
		return ErrEmailTaken
	case "users_nip_uq":
		return ErrNIPTaken
	case "users_client_username_key":
		return ErrUsernameTaken
	case "users_client_simrs_user_id_key":
		return ErrSimrsIDTaken
	}
	if database.IsCheckViolation(err, "users_role_scope") || database.IsForeignKeyViolation(err, "users_role_fkey") {
		return ErrRoleInvalid
	}
	if database.IsCheckViolation(err, "users_username_check") {
		return ErrUsernameInvalid
	}
	return nil
}

func (r *repository) Create(ctx context.Context, db database.DBTX, a *identity.Account) error {
	if db == nil {
		db = r.pool
	}
	err := db.QueryRow(ctx, `
		INSERT INTO account.users (client_id, simrs_user_id, username, password_hash, display_name, email, nip, role, title, must_change_password)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id, created_at`,
		a.ClientID, a.SimrsUserID, a.Username, nullStr(a.PasswordHash), a.DisplayName, nullStr(a.Email), nullStr(a.NIP), a.Role, nullStr(a.Title),
		a.MustChangePassword,
	).Scan(&a.ID, &a.CreatedAt)
	if err != nil {
		if m := mapWriteErr(err); m != nil {
			return m
		}
		return fmt.Errorf("users: create: %w", err)
	}
	return nil
}

func (r *repository) Update(ctx context.Context, a identity.Account) error {
	tag, err := r.pool.Exec(ctx, `UPDATE account.users SET display_name = $3, email = $4, nip = $5, simrs_user_id = $6, role = $7, active = $8, title = $9
		WHERE id = $1 AND client_id = $2`,
		a.ID, a.ClientID, a.DisplayName, nullStr(a.Email), nullStr(a.NIP), a.SimrsUserID, a.Role, a.Active, nullStr(a.Title))
	if err != nil {
		if m := mapWriteErr(err); m != nil {
			return m
		}
		return fmt.Errorf("users: update: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return identity.ErrUserNotFound
	}
	return nil
}

func (r *repository) SetPasswordHash(ctx context.Context, id uuid.UUID, hash string, mustChange bool) error {
	if _, err := r.pool.Exec(ctx, `UPDATE account.users SET password_hash = $2, must_change_password = $3,
		token_version = token_version + 1, failed_logins = 0, locked_until = NULL WHERE id = $1`, id, hash, mustChange); err != nil {
		return fmt.Errorf("users: set password: %w", err)
	}
	return nil
}

func (r *repository) RecordLogin(ctx context.Context, id uuid.UUID, at time.Time) error {
	if _, err := r.pool.Exec(ctx, `UPDATE account.users SET last_login_at = $2, failed_logins = 0, locked_until = NULL WHERE id = $1`, id, at); err != nil {
		return fmt.Errorf("users: catat login: %w", err)
	}
	return nil
}

// RecordLoginFailure menghitung satu kegagalan secara atomik; pada kegagalan ke-max akun dikunci dan hitungan diulang.
func (r *repository) RecordLoginFailure(ctx context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error) {
	var locked bool
	var until *time.Time
	err := r.pool.QueryRow(ctx, `UPDATE account.users SET
			locked_until  = CASE WHEN failed_logins + 1 >= $2 THEN $3::timestamptz ELSE locked_until END,
			failed_logins = CASE WHEN failed_logins + 1 >= $2 THEN 0 ELSE failed_logins + 1 END
		WHERE id = $1 RETURNING failed_logins = 0, locked_until`, id, max, at.Add(lock)).Scan(&locked, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, identity.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("users: catat gagal login: %w", err)
	}
	if !locked {
		return nil, nil
	}
	return until, nil
}

// RevokeToken mencatat token yang dicabut dan sekaligus membuang catatan token yang sudah kedaluwarsa.
func (r *repository) RevokeToken(ctx context.Context, userID, jti uuid.UUID, expiresAt time.Time) error {
	_, err := r.pool.Exec(ctx, `WITH swept AS (DELETE FROM account.revoked_token WHERE expires_at < now())
		INSERT INTO account.revoked_token (jti, user_id, expires_at) VALUES ($2, $1, $3) ON CONFLICT (jti) DO NOTHING`, userID, jti, expiresAt)
	if err != nil {
		return fmt.Errorf("users: cabut token: %w", err)
	}
	return nil
}

func (r *repository) CountActive(ctx context.Context, clientID uuid.UUID, role string, exclude uuid.UUID) (int, error) {
	var n int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM account.users WHERE client_id = $1 AND role = $2 AND active AND id <> $3`,
		clientID, role, exclude).Scan(&n); err != nil {
		return 0, fmt.Errorf("users: hitung aktif: %w", err)
	}
	return n, nil
}

func scanRole(row pgx.CollectableRow) (Role, error) {
	var r Role
	return r, row.Scan(&r.Code, &r.Label, &r.Scope, &r.Rank, &r.Description)
}

func (r *repository) RolesFor(ctx context.Context, db database.DBTX, clientID uuid.UUID) ([]Role, error) {
	if db == nil {
		db = r.pool
	}
	rows, err := db.Query(ctx, `SELECT r.code, r.label, r.scope, r.rank, r.description FROM account.role r
		WHERE r.scope = (SELECT CASE WHEN is_platform THEN 'platform' ELSE 'hospital' END FROM tenant.client WHERE id = $1) ORDER BY r.rank`, clientID)
	if err != nil {
		return nil, fmt.Errorf("users: peran: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRole)
	if err != nil {
		return nil, fmt.Errorf("users: scan peran: %w", err)
	}
	return out, nil
}

func (r *repository) RoleCatalog(ctx context.Context) ([]Role, error) {
	rows, err := r.pool.Query(ctx, `SELECT code, label, scope, rank, description FROM account.role ORDER BY rank`)
	if err != nil {
		return nil, fmt.Errorf("users: katalog peran: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRole)
	if err != nil {
		return nil, fmt.Errorf("users: scan peran: %w", err)
	}
	return out, nil
}

func (r *repository) Me(ctx context.Context, id uuid.UUID) (Me, error) {
	var m Me
	err := r.pool.QueryRow(ctx, `SELECT u.id, u.client_id, u.username, COALESCE(u.email, ''), COALESCE(u.nip, ''), u.simrs_user_id, u.display_name,
		u.role, COALESCE(u.title, ''), '', u.active, u.last_login_at, u.created_at, u.must_change_password, c.name, r.label, COALESCE(c.consent_text, '')
		FROM account.users u JOIN tenant.client c ON c.id = u.client_id JOIN account.role r ON r.code = u.role WHERE u.id = $1`, id,
	).Scan(&m.ID, &m.ClientID, &m.Username, &m.Email, &m.NIP, &m.SimrsUserID, &m.DisplayName, &m.Role, &m.Title, &m.PasswordHash,
		&m.Active, &m.LastLoginAt, &m.CreatedAt, &m.MustChangePassword, &m.ClientName, &m.RoleLabel, &m.ConsentText)
	if errors.Is(err, pgx.ErrNoRows) {
		return Me{}, identity.ErrUserNotFound
	}
	if err != nil {
		return Me{}, fmt.Errorf("users: profil: %w", err)
	}
	return m, nil
}

func (r *repository) HospitalExists(ctx context.Context, id uuid.UUID) (bool, error) {
	var ok bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant.client WHERE id = $1 AND NOT is_platform)`, id).Scan(&ok); err != nil {
		return false, fmt.Errorf("users: cek RS: %w", err)
	}
	return ok, nil
}

func (r *repository) UpsertSimrsUser(ctx context.Context, clientID uuid.UUID, simrsUserID, displayName string) (uuid.UUID, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `
		INSERT INTO account.users (client_id, simrs_user_id, username, display_name) VALUES ($1, $2, $2, $3)
		ON CONFLICT (client_id, simrs_user_id) DO UPDATE SET display_name = EXCLUDED.display_name RETURNING id`,
		clientID, simrsUserID, displayName).Scan(&id)
	if err != nil {
		if m := mapWriteErr(err); m != nil {
			return uuid.Nil, m
		}
		return uuid.Nil, fmt.Errorf("users: upsert dokter SIMRS: %w", err)
	}
	return id, nil
}
