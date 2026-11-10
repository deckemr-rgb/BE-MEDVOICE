-- Akun pengguna (dokter, admin RS, superadmin) dan daftar peran.
CREATE SCHEMA account;

-- Sumber tunggal daftar peran. Hak akses ditegakkan kode (middleware.RequireRole); tabel ini menyimpan nama, cakupan
-- (hospital = di dalam satu RS, platform = lintas RS), urutan, dan penjelasan.
CREATE TABLE account.role (
    code        text    PRIMARY KEY,
    label       text    NOT NULL,
    scope       text    NOT NULL,
    rank        integer NOT NULL,                 -- makin besar makin tinggi; dipakai aturan "minimal satu pengelola aktif"
    description text    NOT NULL DEFAULT '',
    CONSTRAINT role_scope_check CHECK (scope IN ('hospital', 'platform')),
    CONSTRAINT role_rank_key    UNIQUE (rank)
);
INSERT INTO account.role (code, label, scope, rank, description) VALUES
 ('dokter',     'Dokter',     'hospital', 1, 'Alur klinis: antrean, rekam konsultasi, review dan setujui SOAP, riwayat sesi sendiri, profil sendiri.'),
 ('admin',      'Admin RS',   'hospital', 2, 'Semua yang bisa dilakukan dokter, ditambah mengelola pengguna, integrasi SIMRS, dan pengaturan rumah sakitnya sendiri.'),
 ('superadmin', 'Superadmin', 'platform', 3, 'Pengelola platform: membuat dan mengatur rumah sakit serta penggunanya. Tidak punya akses data klinis.');

-- Nama tabel jamak karena "user" adalah kata kunci SQL.
CREATE TABLE account.users (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id     uuid        NOT NULL REFERENCES tenant.client(id) ON DELETE CASCADE,
    simrs_user_id text        NOT NULL,                             -- kode dokter di SIMRS
    username      text        NOT NULL,
    password_hash text,                                             -- NULL bila login lewat SSO/SIMRS
    display_name  text        NOT NULL,
    email         text,                                             -- identitas login, unik di seluruh sistem
    nip           text,                                             -- identitas login, unik di seluruh sistem
    role          text        NOT NULL DEFAULT 'dokter' REFERENCES account.role(code),
    title         text,                                             -- jabatan (teks bebas), bukan hak akses
    active        boolean     NOT NULL DEFAULT true,
    last_login_at timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_client_username_key      UNIQUE (client_id, username),
    CONSTRAINT users_client_simrs_user_id_key UNIQUE (client_id, simrs_user_id),
    CONSTRAINT users_username_check CHECK (username ~ '^[A-Za-z0-9._-]{3,60}$'),
    CONSTRAINT users_title_check    CHECK (title IS NULL OR length(title) <= 80)
);
CREATE UNIQUE INDEX users_email_uq ON account.users (lower(email)) WHERE email IS NOT NULL;
CREATE UNIQUE INDEX users_nip_uq   ON account.users (nip) WHERE nip IS NOT NULL;

-- Penjaga di database: peran ber-scope 'platform' hanya di client platform, 'hospital' hanya di RS.
CREATE FUNCTION account.users_role_scope() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE plat boolean; rscope text;
BEGIN
  SELECT is_platform INTO plat FROM tenant.client WHERE id = NEW.client_id;
  SELECT scope INTO rscope FROM account.role WHERE code = NEW.role;
  IF rscope IS DISTINCT FROM (CASE WHEN coalesce(plat, false) THEN 'platform' ELSE 'hospital' END) THEN
    RAISE EXCEPTION 'peran % tidak boleh dipakai di client ini', NEW.role
      USING ERRCODE = 'check_violation', CONSTRAINT = 'users_role_scope';
  END IF;
  RETURN NEW;
END
$$;
CREATE TRIGGER users_role_scope BEFORE INSERT OR UPDATE OF role, client_id ON account.users
  FOR EACH ROW EXECUTE FUNCTION account.users_role_scope();
