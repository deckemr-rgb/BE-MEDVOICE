package users

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"medvoice-server/internal/pkg/database"
)

// roleSelect: peran + izinnya + jumlah pengguna client $1 yang memakainya.
const roleSelect = `SELECT r.code, r.name, r.label, r.scope, r.rank, r.description, r.is_system,
	ARRAY(SELECT rp.permission_code FROM account.role_permission rp WHERE rp.role_code = r.code ORDER BY 1),
	(SELECT count(*) FROM account.users u WHERE u.role = r.code AND u.client_id = $1)
	FROM account.role r`

// roleVisible: peran sistem yang cakupannya cocok dengan jenis client $1, ditambah peran buatan client itu.
const roleVisible = ` WHERE ((r.is_system AND r.scope = (SELECT CASE WHEN is_platform THEN 'platform' ELSE 'hospital' END FROM tenant.client WHERE id = $1))
	OR r.client_id = $1)`

func scanRole(row pgx.Row) (Role, error) {
	var r Role
	err := row.Scan(&r.Code, &r.Name, &r.Label, &r.Scope, &r.Rank, &r.Description, &r.IsSystem, &r.Permissions, &r.Users)
	if r.Permissions == nil {
		r.Permissions = []string{}
	}
	return r, err
}

// RolesFor: peran yang sah untuk client ini, peran sistem lebih dulu (urut dari terendah), lalu peran buatan menurut nama.
func (r *repository) RolesFor(ctx context.Context, db database.DBTX, clientID uuid.UUID) ([]Role, error) {
	if db == nil {
		db = r.pool
	}
	rows, err := db.Query(ctx, roleSelect+roleVisible+` ORDER BY r.is_system DESC, r.rank, lower(r.label)`, clientID)
	if err != nil {
		return nil, fmt.Errorf("users: peran: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Role, error) { return scanRole(row) })
	if err != nil {
		return nil, fmt.Errorf("users: scan peran: %w", err)
	}
	return out, nil
}

func (r *repository) GetRole(ctx context.Context, clientID uuid.UUID, code string) (Role, error) {
	role, err := scanRole(r.pool.QueryRow(ctx, roleSelect+roleVisible+` AND r.code = $2`, clientID, code))
	if errors.Is(err, pgx.ErrNoRows) {
		return Role{}, ErrRoleNotFound // peran RS lain pun 404 (tidak membocorkan)
	}
	if err != nil {
		return Role{}, fmt.Errorf("users: get peran: %w", err)
	}
	return role, nil
}

func (r *repository) RoleCatalog(ctx context.Context) ([]Role, error) {
	rows, err := r.pool.Query(ctx, roleSelect+` WHERE r.is_system AND $1::uuid IS NULL ORDER BY r.rank`, nil)
	if err != nil {
		return nil, fmt.Errorf("users: katalog peran: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Role, error) { return scanRole(row) })
	if err != nil {
		return nil, fmt.Errorf("users: scan peran: %w", err)
	}
	return out, nil
}

func (r *repository) HospitalPermissions(ctx context.Context) ([]Permission, error) {
	rows, err := r.pool.Query(ctx, `SELECT code, scope, label, description FROM account.permission WHERE scope = 'hospital' ORDER BY sort`)
	if err != nil {
		return nil, fmt.Errorf("users: katalog izin: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Permission, error) {
		var p Permission
		return p, row.Scan(&p.Code, &p.Scope, &p.Label, &p.Description)
	})
	if err != nil {
		return nil, fmt.Errorf("users: scan izin: %w", err)
	}
	return out, nil
}

func mapRoleErr(err error) error {
	switch database.UniqueViolationName(err) {
	case "role_client_label_uq":
		return ErrRoleLabelTaken
	case "role_client_name_uq":
		return ErrRoleNameTaken
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return nil
	}
	switch pg.ConstraintName {
	case "users_role_fkey":
		return ErrRoleInUse
	case "users_last_manager":
		return ErrLastAdmin
	case "role_permission_scope", "role_permission_permission_code_fkey":
		return ErrPermissionInvalid
	case "role_label_check":
		return ErrRoleLabelInvalid
	case "role_name_check":
		return ErrRoleNameInvalid
	case "role_desc_check":
		return ErrRoleDescInvalid
	}
	return nil
}

func wrapRole(op string, err error) error {
	if err == nil {
		return nil
	}
	if m := mapRoleErr(err); m != nil {
		return m
	}
	return fmt.Errorf("users: %s: %w", op, err)
}

func setPermissions(ctx context.Context, tx pgx.Tx, code string, perms []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM account.role_permission WHERE role_code = $1 AND NOT (permission_code = ANY($2))`, code, perms); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO account.role_permission (role_code, permission_code) SELECT $1, unnest($2::text[])
		ON CONFLICT DO NOTHING`, code, perms)
	return err
}

func (r *repository) CreateRole(ctx context.Context, clientID uuid.UUID, role Role, record func(db database.DBTX) error) error {
	return wrapRole("buat peran", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO account.role (code, name, label, scope, description, client_id) VALUES ($1, $2, $3, 'hospital', $4, $5)`,
			role.Code, role.Name, role.Label, role.Description, clientID); err != nil {
			return err
		}
		if err := setPermissions(ctx, tx, role.Code, role.Permissions); err != nil {
			return err
		}
		return record(tx)
	}))
}

// UpdateRole mengubah nama/keterangan peran buatan client ini dan, bila setPerms, mengganti seluruh izinnya. Pencabutan
// user:manage yang membuat RS tanpa pengelola aktif ditolak trigger database (ErrLastAdmin).
func (r *repository) UpdateRole(ctx context.Context, clientID uuid.UUID, role Role, setPerms bool, record func(db database.DBTX) error) error {
	return wrapRole("ubah peran", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE account.role SET label = $3, description = $4 WHERE code = $1 AND client_id = $2 AND NOT is_system`,
			role.Code, clientID, role.Label, role.Description)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrRoleNotFound
		}
		if setPerms {
			if err := setPermissions(ctx, tx, role.Code, role.Permissions); err != nil {
				return err
			}
		}
		return record(tx)
	}))
}

func (r *repository) DeleteRole(ctx context.Context, clientID uuid.UUID, code string, record func(db database.DBTX) error) error {
	return wrapRole("hapus peran", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM account.role WHERE code = $1 AND client_id = $2 AND NOT is_system`, code, clientID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrRoleNotFound
		}
		return record(tx)
	}))
}

// CountActiveManagers menghitung pengguna aktif client ini yang perannya memegang user:manage, tanpa exclude.
func (r *repository) CountActiveManagers(ctx context.Context, clientID, exclude uuid.UUID) (int, error) {
	var n int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM account.users u
		JOIN account.role_permission rp ON rp.role_code = u.role AND rp.permission_code = 'user:manage'
		WHERE u.client_id = $1 AND u.active AND u.id <> $2`, clientID, exclude).Scan(&n); err != nil {
		return 0, fmt.Errorf("users: hitung pengelola: %w", err)
	}
	return n, nil
}
