-- RBAC berbasis izin. Rute memeriksa IZIN (mis. "soap:approve"), bukan peran; peran hanyalah kumpulan izin.
-- Tiga peran bawaan (dokter, admin, superadmin) menjadi peran sistem yang tidak bisa diubah; tiap rumah sakit boleh
-- membuat peran sendiri (mis. perawat, auditor) dari izin ber-scope 'hospital'. Satu pengguna tetap satu peran.
CREATE TABLE account.permission (
    code        text    PRIMARY KEY,
    scope       text    NOT NULL,                 -- hospital = dipakai di dalam satu RS, platform = lintas RS
    label       text    NOT NULL,
    description text    NOT NULL DEFAULT '',
    sort        integer NOT NULL,                 -- urutan tampil di layar pengaturan peran
    CONSTRAINT permission_code_check  CHECK (code ~ '^[a-z_]+:[a-z_]+$'),
    CONSTRAINT permission_scope_check CHECK (scope IN ('hospital', 'platform'))
);
INSERT INTO account.permission (code, scope, sort, label, description) VALUES
 ('queue:view',         'hospital', 10,  'Melihat antrean',            'Melihat antrean pasiennya sendiri hari ini.'),
 ('session:record',     'hospital', 20,  'Merekam konsultasi',         'Membuat sesi, merekam dan mengunggah audio, menyelesaikan rekaman.'),
 ('session:read',       'hospital', 30,  'Melihat sesi sendiri',       'Melihat riwayat, transkrip, dan hasil sesi miliknya sendiri.'),
 ('soap:edit',          'hospital', 40,  'Mengedit SOAP & kode',       'Mengubah draf SOAP dan memilih kode diagnosis/tindakan.'),
 ('soap:approve',       'hospital', 50,  'Menyetujui SOAP',            'Menyetujui SOAP sebagai catatan final.'),
 ('soap:submit',        'hospital', 60,  'Mengirim SOAP ke SIMRS',     'Mengirim SOAP yang sudah disetujui ke SIMRS.'),
 ('visit:manage',       'hospital', 70,  'Mengelola antrean & unit',   'Mendaftarkan kunjungan pasien dan mengatur unit/poli.'),
 ('user:manage',        'hospital', 80,  'Mengelola pengguna',         'Menambah, mengubah, menonaktifkan pengguna; mengatur ulang kata sandi.'),
 ('role:manage',        'hospital', 90,  'Mengelola peran & izin',     'Membuat peran rumah sakit dan menentukan izinnya.'),
 ('integration:manage', 'hospital', 100, 'Mengelola integrasi SIMRS',  'Kunci API, webhook, origin, adapter, dan pengiriman ulang.'),
 ('settings:manage',    'hospital', 110, 'Mengelola pengaturan',       'Masa simpan data, masa sesi login, dan teks persetujuan.'),
 ('audit:read',         'hospital', 120, 'Melihat log audit',          'Melihat dan mengunduh log audit.'),
 ('hospital:manage',    'platform', 200, 'Mengelola rumah sakit',      'Membuat dan mengatur rumah sakit serta penggunanya.'),
 ('system:read',        'platform', 210, 'Melihat status sistem',      'Melihat status layanan AI dan nilai bawaan server.');

-- Peran: baris lama menjadi peran sistem (client_id NULL). Peran buatan RS punya client_id dan kode acak ("r-xxxxxxxx").
ALTER TABLE account.role
    DROP CONSTRAINT role_rank_key,
    ALTER COLUMN rank SET DEFAULT 0,
    ADD COLUMN client_id  uuid        REFERENCES tenant.client(id) ON DELETE CASCADE,
    ADD COLUMN is_system  boolean     NOT NULL DEFAULT false,
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
UPDATE account.role SET is_system = true;
ALTER TABLE account.role
    ADD CONSTRAINT role_code_check  CHECK (code ~ '^[a-z0-9][a-z0-9_-]{1,39}$'),
    ADD CONSTRAINT role_label_check CHECK (length(btrim(label)) BETWEEN 1 AND 60),
    ADD CONSTRAINT role_desc_check  CHECK (length(description) <= 300),
    -- peran sistem tidak punya RS; peran buatan selalu milik satu RS dan ber-scope hospital
    ADD CONSTRAINT role_owner_check CHECK ((is_system AND client_id IS NULL) OR (NOT is_system AND client_id IS NOT NULL AND scope = 'hospital'));
CREATE UNIQUE INDEX role_client_label_uq ON account.role (client_id, lower(label)) WHERE client_id IS NOT NULL;

CREATE TABLE account.role_permission (
    role_code       text NOT NULL REFERENCES account.role(code) ON DELETE CASCADE,
    permission_code text NOT NULL REFERENCES account.permission(code),
    PRIMARY KEY (role_code, permission_code)
);
INSERT INTO account.role_permission (role_code, permission_code)
SELECT 'dokter', code FROM account.permission WHERE code IN ('queue:view', 'session:record', 'session:read', 'soap:edit', 'soap:approve', 'soap:submit')
UNION ALL SELECT 'admin', code FROM account.permission WHERE scope = 'hospital'
UNION ALL SELECT 'superadmin', code FROM account.permission WHERE code IN ('hospital:manage', 'system:read', 'user:manage', 'audit:read');
UPDATE account.role SET description = 'Pengelola platform: membuat dan mengatur rumah sakit serta penggunanya, melihat status sistem. Tidak punya akses data klinis.' WHERE code = 'superadmin';

-- Izin sebuah peran harus sesuai cakupannya: peran RS hanya izin 'hospital'. Peran platform (superadmin) boleh memegang
-- izin 'hospital' yang ia pakai pada client platform-nya sendiri (mengelola akun platform, audit platform).
CREATE FUNCTION account.role_permission_scope() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE rscope text; pscope text;
BEGIN
  SELECT scope INTO rscope FROM account.role WHERE code = NEW.role_code;
  SELECT scope INTO pscope FROM account.permission WHERE code = NEW.permission_code;
  IF rscope = 'hospital' AND pscope <> 'hospital' THEN
    RAISE EXCEPTION 'izin % tidak boleh dipasang pada peran rumah sakit', NEW.permission_code
      USING ERRCODE = 'check_violation', CONSTRAINT = 'role_permission_scope';
  END IF;
  RETURN NEW;
END
$$;
CREATE TRIGGER role_permission_scope BEFORE INSERT OR UPDATE ON account.role_permission
  FOR EACH ROW EXECUTE FUNCTION account.role_permission_scope();

-- Penjaga peran pengguna: cakupan peran cocok dengan jenis client, dan peran buatan hanya dipakai di RS pemiliknya.
CREATE OR REPLACE FUNCTION account.users_role_scope() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE plat boolean; rscope text; rclient uuid;
BEGIN
  SELECT is_platform INTO plat FROM tenant.client WHERE id = NEW.client_id;
  SELECT scope, client_id INTO rscope, rclient FROM account.role WHERE code = NEW.role;
  IF rscope IS DISTINCT FROM (CASE WHEN coalesce(plat, false) THEN 'platform' ELSE 'hospital' END)
     OR (rclient IS NOT NULL AND rclient <> NEW.client_id) THEN
    RAISE EXCEPTION 'peran % tidak boleh dipakai di client ini', NEW.role
      USING ERRCODE = 'check_violation', CONSTRAINT = 'users_role_scope';
  END IF;
  RETURN NEW;
END
$$;

-- Setiap client yang punya pengelola pengguna harus tetap punya minimal satu yang aktif. Dijaga di database (bukan hanya
-- di Go) karena dua request paralel yang menonaktifkan pengelola berbeda sama-sama lolos pengecekan di aplikasi;
-- advisory lock per client menyerialkannya. Hanya berlaku bila perubahan itu BENAR-BENAR mengurangi pengelola aktif.
CREATE FUNCTION account.assert_user_manager(cid uuid) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('account.last_manager:' || cid::text));
  IF NOT EXISTS (
    SELECT 1 FROM account.users u JOIN account.role_permission rp ON rp.role_code = u.role AND rp.permission_code = 'user:manage'
    WHERE u.client_id = cid AND u.active
  ) THEN
    RAISE EXCEPTION 'harus tersisa minimal satu pengelola pengguna aktif'
      USING ERRCODE = 'check_violation', CONSTRAINT = 'users_last_manager';
  END IF;
END
$$;

CREATE FUNCTION account.guard_manager_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM account.role_permission WHERE role_code = OLD.role AND permission_code = 'user:manage') THEN
    PERFORM account.assert_user_manager(OLD.client_id);
  END IF;
  RETURN NULL;
END
$$;
CREATE TRIGGER users_guard_last_manager AFTER UPDATE OF role, active ON account.users
  FOR EACH ROW WHEN (OLD.active AND (NOT NEW.active OR NEW.role IS DISTINCT FROM OLD.role))
  EXECUTE FUNCTION account.guard_manager_change();

-- Izin "mengelola pengguna" dicabut dari sebuah peran: setiap RS yang memakai peran itu tetap harus punya pengelola.
CREATE FUNCTION account.guard_manager_revoke() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE cid uuid;
BEGIN
  FOR cid IN SELECT DISTINCT client_id FROM account.users WHERE role = OLD.role_code AND active LOOP
    PERFORM account.assert_user_manager(cid);
  END LOOP;
  RETURN NULL;
END
$$;
CREATE TRIGGER role_permission_guard_last_manager AFTER DELETE ON account.role_permission
  FOR EACH ROW WHEN (OLD.permission_code = 'user:manage')
  EXECUTE FUNCTION account.guard_manager_revoke();
