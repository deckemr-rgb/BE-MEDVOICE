-- Rumah sakit (tenant) dan kunci API-nya. Semua data klinis di skema lain memuat client_id.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE SCHEMA tenant;

CREATE TABLE tenant.client (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name               text        NOT NULL,
    -- Client platform: tempat superadmin tinggal; bukan rumah sakit dan tidak punya data klinis.
    is_platform        boolean     NOT NULL DEFAULT false,
    allowed_origins    text[]      NOT NULL DEFAULT '{}',          -- CORS per RS (skema://host[:port])
    rate_limit_per_min integer     NOT NULL DEFAULT 60,
    monthly_quota      integer,                                    -- NULL = tanpa kuota sesi per bulan
    webhook_url        text,
    simrs_adapter      text        NOT NULL DEFAULT 'mock',
    -- Pengaturan per RS yang boleh diubah admin RS. NULL = pakai nilai bawaan server (.env).
    retention_days     integer,
    session_minutes    integer,
    consent_text       text,
    -- Hasil uji sambungan SIMRS terakhir (halaman Integrasi menampilkan status tanpa menguji ulang).
    last_test_at       timestamptz,
    last_test_ok       boolean,
    last_test_ms       integer,
    last_test_detail   text,
    active             boolean     NOT NULL DEFAULT true,
    created_at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT client_name_key          UNIQUE (name),
    CONSTRAINT client_name_check        CHECK (name ~ '^[a-z0-9][a-z0-9-]{2,59}$'),
    CONSTRAINT client_rate_limit_check  CHECK (rate_limit_per_min > 0),
    CONSTRAINT client_quota_check       CHECK (monthly_quota IS NULL OR monthly_quota > 0),
    CONSTRAINT client_retention_check   CHECK (retention_days IS NULL OR retention_days BETWEEN 1 AND 365),
    CONSTRAINT client_session_check     CHECK (session_minutes IS NULL OR session_minutes BETWEEN 15 AND 1440),
    CONSTRAINT client_consent_check     CHECK (consent_text IS NULL OR length(consent_text) <= 2000)
);
-- Hanya boleh ada satu client platform.
CREATE UNIQUE INDEX client_one_platform_uq ON tenant.client (is_platform) WHERE is_platform;
INSERT INTO tenant.client (name, is_platform) VALUES ('medvoice-platform', true);

CREATE TABLE tenant.api_key (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id    uuid        NOT NULL REFERENCES tenant.client(id) ON DELETE CASCADE,
    key_prefix   text        NOT NULL,                              -- 8 karakter awal, untuk identifikasi
    key_hash     text        NOT NULL,                              -- HMAC saja; kunci asli tidak disimpan
    label        text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz,
    CONSTRAINT api_key_hash_key UNIQUE (key_hash)
);
CREATE INDEX api_key_client_idx ON tenant.api_key (client_id);
