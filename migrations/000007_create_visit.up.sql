-- Unit/poli dan antrean kunjungan pasien per rumah sakit. Menggantikan data contoh adapter "mock": antrean kini
-- berasal dari tabel ini, diisi petugas RS (halaman admin) atau SIMRS lewat kunci API (POST /visits/sync).
-- Tabel ini memuat identitas pasien (nama, no. RM, tanggal lahir): tidak pernah masuk audit maupun log.
CREATE SCHEMA visit;

CREATE TABLE visit.unit (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id  uuid        NOT NULL REFERENCES tenant.client(id) ON DELETE CASCADE,
    name       text        NOT NULL,
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT unit_name_check    CHECK (length(btrim(name)) BETWEEN 1 AND 80),
    CONSTRAINT unit_id_client_key UNIQUE (id, client_id)
);
CREATE UNIQUE INDEX unit_client_name_uq ON visit.unit (client_id, lower(name));

-- Dipakai FK komposit di bawah: dokter sebuah kunjungan harus pengguna RS yang sama.
ALTER TABLE account.users ADD CONSTRAINT users_id_client_key UNIQUE (id, client_id);

CREATE TABLE visit.entry (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id    uuid        NOT NULL REFERENCES tenant.client(id) ON DELETE CASCADE,
    unit_id      uuid        NOT NULL,
    doctor_id    uuid        NOT NULL,
    no_rawat     text        NOT NULL,                    -- nomor rawat/kunjungan; kunci yang sama dipakai consult.session
    visit_date   date        NOT NULL,
    visit_time   time,
    patient_name text        NOT NULL,
    patient_rm   text        NOT NULL,
    sex          text        NOT NULL,
    birth_date   date        NOT NULL,
    complaint    text,
    state        text        NOT NULL DEFAULT 'menunggu',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT entry_unit_fkey         FOREIGN KEY (unit_id, client_id)   REFERENCES visit.unit(id, client_id),
    CONSTRAINT entry_doctor_fkey       FOREIGN KEY (doctor_id, client_id) REFERENCES account.users(id, client_id),
    CONSTRAINT entry_client_rawat_key  UNIQUE (client_id, no_rawat),
    CONSTRAINT entry_no_rawat_check    CHECK (length(btrim(no_rawat)) BETWEEN 1 AND 100),
    CONSTRAINT entry_name_check        CHECK (length(btrim(patient_name)) BETWEEN 1 AND 200),
    CONSTRAINT entry_rm_check          CHECK (length(btrim(patient_rm)) BETWEEN 1 AND 40),
    CONSTRAINT entry_sex_check         CHECK (sex IN ('L', 'P')),
    CONSTRAINT entry_birth_check       CHECK (birth_date <= visit_date AND birth_date >= DATE '1900-01-01'),
    CONSTRAINT entry_complaint_check   CHECK (complaint IS NULL OR length(complaint) <= 300),
    CONSTRAINT entry_state_check       CHECK (state IN ('menunggu', 'belum_hadir', 'batal'))
);
CREATE INDEX entry_doctor_date_idx ON visit.entry (doctor_id, visit_date);
CREATE INDEX entry_client_date_idx ON visit.entry (client_id, visit_date);

-- Adapter bawaan "internal" (antrean dari tabel di atas) menggantikan "mock".
ALTER TABLE tenant.client ALTER COLUMN simrs_adapter SET DEFAULT 'internal';
UPDATE tenant.client SET simrs_adapter = 'internal' WHERE simrs_adapter = 'mock';
