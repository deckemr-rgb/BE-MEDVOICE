package visits

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

type repository struct {
	pool  *pgxpool.Pool
	audit auditlog.Recorder
}

func NewRepository(pool *pgxpool.Pool, audit auditlog.Recorder) Repository {
	return &repository{pool: pool, audit: audit}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

// mapWriteErr menerjemahkan pelanggaran constraint menjadi error bisnis; nil bila bukan pelanggaran yang dikenal.
func mapWriteErr(err error) error {
	switch database.UniqueViolationName(err) {
	case "unit_client_name_uq":
		return ErrUnitNameTaken
	case "entry_client_rawat_key":
		return ErrNoRawatTaken
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return nil
	}
	switch pg.ConstraintName {
	case "entry_unit_fkey":
		return ErrUnitInvalid
	case "entry_doctor_fkey":
		return ErrDoctorInvalid
	case "unit_name_check":
		return ErrUnitNameBad
	case "entry_no_rawat_check":
		return ErrNoRawatInvalid
	case "entry_name_check", "entry_rm_check":
		return ErrPatientInvalid
	case "entry_sex_check":
		return ErrSexInvalid
	case "entry_birth_check":
		return ErrBirthInvalid
	case "entry_complaint_check":
		return ErrComplaintLong
	case "entry_state_check":
		return ErrStateInvalid
	}
	if pg.Code == "22007" || pg.Code == "22008" { // format/rentang tanggal-jam tidak valid
		return ErrDateInvalid
	}
	return nil
}

func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	if m := mapWriteErr(err); m != nil {
		return m
	}
	return fmt.Errorf("visits: %s: %w", op, err)
}

// ---- unit

func (r *repository) ListUnits(ctx context.Context, clientID uuid.UUID) ([]Unit, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, client_id, name, active, created_at FROM visit.unit WHERE client_id = $1
		ORDER BY active DESC, lower(name)`, clientID)
	if err != nil {
		return nil, fmt.Errorf("visits: daftar unit: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Unit, error) {
		var u Unit
		return u, row.Scan(&u.ID, &u.ClientID, &u.Name, &u.Active, &u.CreatedAt)
	})
	if err != nil {
		return nil, fmt.Errorf("visits: scan unit: %w", err)
	}
	return out, nil
}

func (r *repository) GetUnit(ctx context.Context, clientID, id uuid.UUID) (Unit, error) {
	var u Unit
	err := r.pool.QueryRow(ctx, `SELECT id, client_id, name, active, created_at FROM visit.unit WHERE id = $1 AND client_id = $2`, id, clientID).
		Scan(&u.ID, &u.ClientID, &u.Name, &u.Active, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Unit{}, ErrUnitNotFound // unit RS lain pun 404 (tidak membocorkan)
	}
	if err != nil {
		return Unit{}, fmt.Errorf("visits: get unit: %w", err)
	}
	return u, nil
}

func (r *repository) CreateUnit(ctx context.Context, u *Unit, e auditlog.Entry) error {
	return wrap("buat unit", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO visit.unit (client_id, name) VALUES ($1, $2) RETURNING id, active, created_at`,
			u.ClientID, u.Name).Scan(&u.ID, &u.Active, &u.CreatedAt); err != nil {
			return err
		}
		e.Entity, e.EntityID = "visit_unit", u.ID.String()
		return r.audit.Record(ctx, tx, e)
	}))
}

func (r *repository) UpdateUnit(ctx context.Context, u Unit, e auditlog.Entry) error {
	return wrap("ubah unit", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE visit.unit SET name = $3, active = $4 WHERE id = $1 AND client_id = $2`, u.ID, u.ClientID, u.Name, u.Active)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrUnitNotFound
		}
		e.Entity, e.EntityID = "visit_unit", u.ID.String()
		return r.audit.Record(ctx, tx, e)
	}))
}

func (r *repository) EnsureUnit(ctx context.Context, clientID uuid.UUID, name string) (uuid.UUID, error) {
	var id uuid.UUID
	// DO UPDATE tanpa perubahan nyata supaya RETURNING tetap mengembalikan baris yang sudah ada.
	err := r.pool.QueryRow(ctx, `INSERT INTO visit.unit (client_id, name) VALUES ($1, $2)
		ON CONFLICT (client_id, lower(name)) DO UPDATE SET name = visit.unit.name RETURNING id`, clientID, name).Scan(&id)
	return id, wrap("pastikan unit", err)
}

// ---- kunjungan

const entrySelect = `SELECT e.id, e.client_id, e.unit_id, u.name, e.doctor_id, d.display_name, d.simrs_user_id, e.no_rawat,
	to_char(e.visit_date, 'YYYY-MM-DD'), COALESCE(to_char(e.visit_time, 'HH24:MI'), ''), e.patient_name, e.patient_rm, e.sex,
	to_char(e.birth_date, 'YYYY-MM-DD'), COALESCE(e.complaint, ''), e.state
	FROM visit.entry e JOIN visit.unit u ON u.id = e.unit_id JOIN account.users d ON d.id = e.doctor_id`

func scanEntry(row pgx.Row) (Entry, error) {
	var e Entry
	err := row.Scan(&e.ID, &e.ClientID, &e.UnitID, &e.UnitName, &e.DoctorID, &e.DoctorName, &e.DoctorSimrsID, &e.NoRawat, &e.VisitDate,
		&e.VisitTime, &e.PatientName, &e.PatientRM, &e.Sex, &e.BirthDate, &e.Complaint, &e.State)
	return e, err
}

func collectEntries(rows pgx.Rows, err error) ([]Entry, error) {
	if err != nil {
		return nil, fmt.Errorf("visits: daftar kunjungan: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) { return scanEntry(row) })
	if err != nil {
		return nil, fmt.Errorf("visits: scan kunjungan: %w", err)
	}
	return out, nil
}

func (r *repository) ListEntries(ctx context.Context, f EntryFilter) ([]Entry, error) {
	return collectEntries(r.pool.Query(ctx, entrySelect+` WHERE e.client_id = $1 AND e.visit_date = $2::date
		AND ($3::uuid IS NULL OR e.unit_id = $3) AND ($4::uuid IS NULL OR e.doctor_id = $4)
		ORDER BY e.visit_time NULLS LAST, e.created_at`, f.ClientID, f.Date, nullUUID(f.UnitID), nullUUID(f.DoctorID)))
}

func (r *repository) GetEntry(ctx context.Context, clientID, id uuid.UUID) (Entry, error) {
	e, err := scanEntry(r.pool.QueryRow(ctx, entrySelect+` WHERE e.id = $1 AND e.client_id = $2`, id, clientID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, ErrEntryNotFound // kunjungan RS lain pun 404 (tidak membocorkan)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("visits: get kunjungan: %w", err)
	}
	return e, nil
}

func (r *repository) CreateEntry(ctx context.Context, en *Entry, e auditlog.Entry) error {
	return wrap("buat kunjungan", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO visit.entry (client_id, unit_id, doctor_id, no_rawat, visit_date, visit_time, patient_name,
				patient_rm, sex, birth_date, complaint, state)
			VALUES ($1, $2, $3, $4, $5::date, $6::time, $7, $8, $9, $10::date, $11, $12) RETURNING id`,
			en.ClientID, en.UnitID, en.DoctorID, en.NoRawat, en.VisitDate, nullStr(en.VisitTime), en.PatientName, en.PatientRM, en.Sex,
			en.BirthDate, nullStr(en.Complaint), en.State).Scan(&en.ID); err != nil {
			return err
		}
		e.Entity, e.EntityID = "visit_entry", en.ID.String()
		return r.audit.Record(ctx, tx, e)
	}))
}

func (r *repository) UpdateEntry(ctx context.Context, en Entry, e auditlog.Entry) error {
	return wrap("ubah kunjungan", database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE visit.entry SET unit_id = $3, doctor_id = $4, visit_date = $5::date, visit_time = $6::time,
				patient_name = $7, patient_rm = $8, sex = $9, birth_date = $10::date, complaint = $11, state = $12, updated_at = now()
			WHERE id = $1 AND client_id = $2`,
			en.ID, en.ClientID, en.UnitID, en.DoctorID, en.VisitDate, nullStr(en.VisitTime), en.PatientName, en.PatientRM, en.Sex,
			en.BirthDate, nullStr(en.Complaint), en.State)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrEntryNotFound
		}
		e.Entity, e.EntityID = "visit_entry", en.ID.String()
		return r.audit.Record(ctx, tx, e)
	}))
}

func (r *repository) UpsertEntry(ctx context.Context, en Entry) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO visit.entry (client_id, unit_id, doctor_id, no_rawat, visit_date, visit_time, patient_name,
			patient_rm, sex, birth_date, complaint, state)
		VALUES ($1, $2, $3, $4, $5::date, $6::time, $7, $8, $9, $10::date, $11, $12)
		ON CONFLICT (client_id, no_rawat) DO UPDATE SET unit_id = EXCLUDED.unit_id, doctor_id = EXCLUDED.doctor_id,
			visit_date = EXCLUDED.visit_date, visit_time = EXCLUDED.visit_time, patient_name = EXCLUDED.patient_name,
			patient_rm = EXCLUDED.patient_rm, sex = EXCLUDED.sex, birth_date = EXCLUDED.birth_date, complaint = EXCLUDED.complaint,
			state = EXCLUDED.state, updated_at = now()`,
		en.ClientID, en.UnitID, en.DoctorID, en.NoRawat, en.VisitDate, nullStr(en.VisitTime), en.PatientName, en.PatientRM, en.Sex,
		en.BirthDate, nullStr(en.Complaint), en.State)
	return wrap("simpan kunjungan", err)
}

func (r *repository) ListDoctors(ctx context.Context, clientID uuid.UUID) ([]Doctor, error) {
	rows, err := r.pool.Query(ctx, `SELECT u.id, u.display_name, u.simrs_user_id, COALESCE(u.title, '') FROM account.users u
		WHERE u.client_id = $1 AND u.active
		  AND EXISTS (SELECT 1 FROM account.role_permission rp WHERE rp.role_code = u.role AND rp.permission_code = 'session:record')
		ORDER BY lower(u.display_name)`, clientID)
	if err != nil {
		return nil, fmt.Errorf("visits: daftar dokter: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Doctor, error) {
		var d Doctor
		return d, row.Scan(&d.ID, &d.DisplayName, &d.SimrsUserID, &d.Title)
	})
	if err != nil {
		return nil, fmt.Errorf("visits: scan dokter: %w", err)
	}
	return out, nil
}

func (r *repository) DoctorBySimrsID(ctx context.Context, clientID uuid.UUID, simrsUserID string) (uuid.UUID, bool, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `SELECT id FROM account.users WHERE client_id = $1 AND simrs_user_id = $2 AND active`, clientID, simrsUserID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("visits: cari dokter: %w", err)
	}
	return id, true, nil
}

func (r *repository) PurgeOlderThan(ctx context.Context, defaultDays int) (map[uuid.UUID]int, error) {
	rows, err := r.pool.Query(ctx, `WITH gone AS (
			DELETE FROM visit.entry e USING tenant.client c
			WHERE c.id = e.client_id AND e.visit_date < current_date - COALESCE(c.retention_days, $1) RETURNING e.client_id)
		SELECT client_id, count(*) FROM gone GROUP BY client_id`, defaultDays)
	if err != nil {
		return nil, fmt.Errorf("visits: hapus kunjungan lewat retensi: %w", err)
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("visits: scan retensi: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (r *repository) RecordAudit(ctx context.Context, e auditlog.Entry) error {
	return r.audit.Record(ctx, nil, e)
}

// ---- adapter

func (r *repository) QueueForDoctor(ctx context.Context, clientID uuid.UUID, doctorSimrsID, date string) ([]Entry, error) {
	return collectEntries(r.pool.Query(ctx, entrySelect+` WHERE e.client_id = $1 AND d.simrs_user_id = $2 AND e.visit_date = $3::date
		AND e.state <> 'batal' ORDER BY e.visit_time NULLS LAST, e.created_at`, clientID, doctorSimrsID, date))
}

func (r *repository) EntryByNoRawat(ctx context.Context, clientID uuid.UUID, noRawat string) (Entry, bool, error) {
	e, err := scanEntry(r.pool.QueryRow(ctx, entrySelect+` WHERE e.client_id = $1 AND e.no_rawat = $2`, clientID, noRawat))
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("visits: cari kunjungan: %w", err)
	}
	return e, true, nil
}
