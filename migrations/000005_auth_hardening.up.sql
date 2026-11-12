-- Pengerasan autentikasi: pencabutan token, wajib ganti kata sandi sementara, dan kunci akun setelah gagal login berulang.
ALTER TABLE account.users
    -- Dinaikkan setiap kata sandi berubah: semua token login lama (klaim "ver" berbeda) langsung tidak berlaku.
    ADD COLUMN token_version        integer     NOT NULL DEFAULT 0,
    -- Kata sandi dipasang orang lain (admin/CLI): pengguna wajib menggantinya sebelum memakai fitur lain.
    ADD COLUMN must_change_password boolean     NOT NULL DEFAULT false,
    ADD COLUMN failed_logins        integer     NOT NULL DEFAULT 0,
    ADD COLUMN locked_until         timestamptz,                        -- NULL = tidak terkunci
    ADD CONSTRAINT users_token_version_check CHECK (token_version >= 0),
    ADD CONSTRAINT users_failed_logins_check CHECK (failed_logins >= 0);

-- Token yang dicabut lewat logout (per token, menurut klaim "jti"). Baris dibuang setelah token kedaluwarsa.
CREATE TABLE account.revoked_token (
    jti        uuid        PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES account.users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX revoked_token_expires_idx ON account.revoked_token (expires_at);
