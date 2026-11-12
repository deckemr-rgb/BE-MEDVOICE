package tenant

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
)

type repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) Repository {
	return &repository{pool: pool}
}

const clientSelect = `SELECT c.id, c.name, c.is_platform, c.allowed_origins, c.rate_limit_per_min, c.monthly_quota, COALESCE(c.webhook_url, ''),
	c.simrs_adapter, c.retention_days, c.session_minutes, COALESCE(c.consent_text, ''), c.last_test_at, c.last_test_ok, c.last_test_ms,
	COALESCE(c.last_test_detail, ''), c.active, c.created_at FROM tenant.client c`

func scanClient(row pgx.Row) (Client, error) {
	var c Client
	var testOK *bool
	var testMs *int
	var testDetail string
	var lastAt pgxTime
	err := row.Scan(&c.ID, &c.Name, &c.IsPlatform, &c.AllowedOrigins, &c.RateLimit, &c.MonthlyQuota, &c.WebhookURL, &c.Adapter,
		&c.RetentionDays, &c.SessionMinutes, &c.ConsentText, &lastAt, &testOK, &testMs, &testDetail, &c.Active, &c.CreatedAt)
	if err != nil {
		return Client{}, err
	}
	if lastAt.Valid {
		c.LastTest = &identity.ConnectionTest{At: lastAt.Time, LatencyMs: testMs, Detail: testDetail}
		if testOK != nil {
			c.LastTest.OK = *testOK
		}
	}
	if c.AllowedOrigins == nil {
		c.AllowedOrigins = []string{}
	}
	return c, nil
}

func (r *repository) Get(ctx context.Context, id uuid.UUID) (Client, error) {
	c, err := scanClient(r.pool.QueryRow(ctx, clientSelect+` WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Client{}, identity.ErrClientNotFound
	}
	if err != nil {
		return Client{}, fmt.Errorf("tenant: get: %w", err)
	}
	return c, nil
}

func (r *repository) FindByAPIKeyHash(ctx context.Context, hash string) (Client, uuid.UUID, error) {
	var keyID uuid.UUID
	if err := r.pool.QueryRow(ctx, `SELECT k.id FROM tenant.api_key k JOIN tenant.client c ON c.id = k.client_id
		WHERE k.key_hash = $1 AND k.revoked_at IS NULL AND c.active`, hash).Scan(&keyID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Client{}, uuid.Nil, identity.ErrClientNotFound
		}
		return Client{}, uuid.Nil, fmt.Errorf("tenant: cari kunci: %w", err)
	}
	c, err := scanClient(r.pool.QueryRow(ctx, clientSelect+` JOIN tenant.api_key k ON k.client_id = c.id WHERE k.id = $1`, keyID))
	if err != nil {
		return Client{}, uuid.Nil, fmt.Errorf("tenant: client kunci: %w", err)
	}
	return c, keyID, nil
}

func (r *repository) TouchAPIKey(ctx context.Context, keyID uuid.UUID) error {
	if _, err := r.pool.Exec(ctx, `UPDATE tenant.api_key SET last_used_at = now() WHERE id = $1`, keyID); err != nil {
		return fmt.Errorf("tenant: touch kunci: %w", err)
	}
	return nil
}

func (r *repository) KnownOrigins(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT DISTINCT o FROM tenant.client c, unnest(c.allowed_origins) AS o WHERE c.active`)
	if err != nil {
		return nil, fmt.Errorf("tenant: origins: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("tenant: scan origins: %w", err)
	}
	return out, nil
}

func (r *repository) ListKeys(ctx context.Context, clientID uuid.UUID) ([]APIKey, error) {
	rows, err := r.pool.Query(ctx, `SELECT key_prefix, COALESCE(label, ''), created_at, last_used_at, revoked_at FROM tenant.api_key
		WHERE client_id = $1 ORDER BY created_at DESC`, clientID)
	if err != nil {
		return nil, fmt.Errorf("tenant: list kunci: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIKey, error) {
		var k APIKey
		return k, row.Scan(&k.Prefix, &k.Label, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	})
	if err != nil {
		return nil, fmt.Errorf("tenant: scan kunci: %w", err)
	}
	return out, nil
}

func (r *repository) CreateKey(ctx context.Context, clientID uuid.UUID, prefix, hash, label string) error {
	if _, err := r.pool.Exec(ctx, `INSERT INTO tenant.api_key (client_id, key_prefix, key_hash, label) VALUES ($1, $2, $3, $4)`,
		clientID, prefix, hash, label); err != nil {
		return fmt.Errorf("tenant: buat kunci: %w", err)
	}
	return nil
}

func (r *repository) RevokeKey(ctx context.Context, clientID uuid.UUID, prefix string) (bool, error) {
	tag, err := r.pool.Exec(ctx, `UPDATE tenant.api_key SET revoked_at = now() WHERE client_id = $1 AND key_prefix = $2 AND revoked_at IS NULL`, clientID, prefix)
	if err != nil {
		return false, fmt.Errorf("tenant: cabut kunci: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (r *repository) SetWebhook(ctx context.Context, clientID uuid.UUID, url string) error {
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET webhook_url = $2 WHERE id = $1`, clientID, nullStr(url))
	return wrap("set webhook", err)
}

func (r *repository) SetAdapter(ctx context.Context, clientID uuid.UUID, adapter string) error {
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET simrs_adapter = $2 WHERE id = $1`, clientID, adapter)
	return wrap("set adapter", err)
}

func (r *repository) SetOrigins(ctx context.Context, clientID uuid.UUID, origins []string) error {
	if origins == nil {
		origins = []string{}
	}
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET allowed_origins = $2 WHERE id = $1`, clientID, origins)
	return wrap("set origins", err)
}

func (r *repository) SaveTest(ctx context.Context, clientID uuid.UUID, ok bool, ms *int, detail string) error {
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET last_test_at = now(), last_test_ok = $2, last_test_ms = $3, last_test_detail = $4 WHERE id = $1`,
		clientID, ok, ms, detail)
	return wrap("simpan uji", err)
}

func (r *repository) SetPrivacy(ctx context.Context, clientID uuid.UUID, retentionDays *int, consentText string) error {
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET retention_days = $2, consent_text = $3 WHERE id = $1`, clientID, retentionDays, nullStr(consentText))
	return wrap("set privasi", err)
}

func (r *repository) SetSecurity(ctx context.Context, clientID uuid.UUID, sessionMinutes *int) error {
	_, err := r.pool.Exec(ctx, `UPDATE tenant.client SET session_minutes = $2 WHERE id = $1`, clientID, sessionMinutes)
	return wrap("set keamanan", err)
}

func (r *repository) IntegrationStats(ctx context.Context, clientID uuid.UUID) (IntegrationStats, error) {
	var s IntegrationStats
	err := r.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM consult.session WHERE client_id = $1 AND created_at >= date_trunc('month', now())),
		(SELECT max(submitted_at) FROM consult.submission WHERE client_id = $1),
		(SELECT max(submitted_at) FROM consult.submission WHERE client_id = $1 AND status = 'succeeded'),
		(SELECT count(*) FROM consult.submission WHERE client_id = $1 AND status = 'failed' AND submitted_at > now() - interval '7 days')`,
		clientID).Scan(&s.SessionsThisMonth, &s.LastSubmissionAt, &s.LastSuccessAt, &s.Failed7d)
	return s, wrap("statistik integrasi", err)
}

func (r *repository) TranscriptStats(ctx context.Context, clientID uuid.UUID) (TranscriptStats, error) {
	var s TranscriptStats
	err := r.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE purged_at IS NULL), count(*) FILTER (WHERE purged_at IS NULL AND purge_after < now())
		FROM consult.transcript WHERE client_id = $1`, clientID).Scan(&s.Stored, &s.DueForPurge)
	return s, wrap("statistik transkrip", err)
}

func (r *repository) RoleCatalog(ctx context.Context) ([]Role, error) {
	rows, err := r.pool.Query(ctx, `SELECT code, label, scope, rank, description FROM account.role WHERE is_system ORDER BY rank`)
	if err != nil {
		return nil, wrap("katalog peran", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Role, error) {
		var x Role
		return x, row.Scan(&x.Code, &x.Label, &x.Scope, &x.Rank, &x.Description)
	})
	return out, wrap("scan peran", err)
}

// hospitalSQL: RS beserta ringkasan pemakaiannya (membaca account/consult lewat SQL; hanya membaca).
const hospitalSQL = `SELECT c.id, c.name, c.is_platform, c.allowed_origins, c.rate_limit_per_min, c.monthly_quota, COALESCE(c.webhook_url, ''),
	c.simrs_adapter, c.retention_days, c.session_minutes, COALESCE(c.consent_text, ''), c.last_test_at, c.last_test_ok, c.last_test_ms,
	COALESCE(c.last_test_detail, ''), c.active, c.created_at,
	(SELECT count(*) FROM account.users u WHERE u.client_id = c.id AND u.active),
	(SELECT count(*) FROM account.users u JOIN account.role_permission rp ON rp.role_code = u.role AND rp.permission_code = 'user:manage'
		WHERE u.client_id = c.id AND u.active),
	(SELECT count(*) FROM consult.session s WHERE s.client_id = c.id AND s.created_at >= date_trunc('month', now()))
	FROM tenant.client c WHERE NOT c.is_platform`

func scanHospital(row pgx.CollectableRow) (Hospital, error) {
	var h Hospital
	var lastAt pgxTime
	var testOK *bool
	var testMs *int
	var testDetail string
	err := row.Scan(&h.ID, &h.Name, &h.IsPlatform, &h.AllowedOrigins, &h.RateLimit, &h.MonthlyQuota, &h.WebhookURL, &h.Adapter,
		&h.RetentionDays, &h.SessionMinutes, &h.ConsentText, &lastAt, &testOK, &testMs, &testDetail, &h.Active, &h.CreatedAt,
		&h.ActiveUsers, &h.ActiveAdmins, &h.SessionsThisMonth)
	if err != nil {
		return Hospital{}, err
	}
	if lastAt.Valid {
		h.LastTest = &identity.ConnectionTest{At: lastAt.Time, LatencyMs: testMs, Detail: testDetail}
		if testOK != nil {
			h.LastTest.OK = *testOK
		}
	}
	return h, nil
}

func (r *repository) ListHospitals(ctx context.Context) ([]Hospital, error) {
	rows, err := r.pool.Query(ctx, hospitalSQL+` ORDER BY lower(c.name)`)
	if err != nil {
		return nil, wrap("list RS", err)
	}
	out, err := pgx.CollectRows(rows, scanHospital)
	return out, wrap("scan RS", err)
}

func (r *repository) GetHospital(ctx context.Context, id uuid.UUID) (Hospital, error) {
	rows, err := r.pool.Query(ctx, hospitalSQL+` AND c.id = $1`, id)
	if err != nil {
		return Hospital{}, wrap("get RS", err)
	}
	h, err := pgx.CollectExactlyOneRow(rows, scanHospital)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hospital{}, ErrHospitalNotFound
	}
	return h, wrap("scan RS", err)
}

func (r *repository) CreateHospital(ctx context.Context, name string, rateLimit int, quota *int, then func(tx pgx.Tx, id uuid.UUID) error) (uuid.UUID, error) {
	var id uuid.UUID
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO tenant.client (name, rate_limit_per_min, monthly_quota) VALUES ($1, $2, $3) RETURNING id`,
			name, rateLimit, quota).Scan(&id); err != nil {
			if database.IsUniqueViolation(err, "client_name_key") {
				return ErrHospitalNameTaken
			}
			if database.IsCheckViolation(err, "client_name_check") {
				return ErrHospitalNameFormat
			}
			return err
		}
		return then(tx, id)
	})
	return id, wrap("buat RS", err)
}

func (r *repository) UpdateHospital(ctx context.Context, id uuid.UUID, active bool, rateLimit int, quota *int) error {
	tag, err := r.pool.Exec(ctx, `UPDATE tenant.client SET active = $2, rate_limit_per_min = $3, monthly_quota = $4 WHERE id = $1 AND NOT is_platform`,
		id, active, rateLimit, quota)
	if err != nil {
		return wrap("ubah RS", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrHospitalNotFound
	}
	return nil
}

func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var ae *apperror.Error
	if errors.As(err, &ae) {
		return err
	}
	return fmt.Errorf("tenant: %s: %w", op, err)
}
