-- Kode role yang dipilih pengelola (mis. "perawat_igd"), seperti di SIMRS: stabil, huruf kecil, dan unik di dalam satu
-- rumah sakit. Kolom `code` tetap menjadi kunci internal yang unik lintas RS (dirujuk account.users.role); `name` adalah
-- kode yang dilihat manusia. Untuk peran sistem keduanya sama.
ALTER TABLE account.role ADD COLUMN name text;
UPDATE account.role SET name = code;
ALTER TABLE account.role
    ALTER COLUMN name SET NOT NULL,
    ADD CONSTRAINT role_name_check CHECK (name ~ '^[a-z0-9][a-z0-9_-]{1,39}$');
CREATE UNIQUE INDEX role_client_name_uq ON account.role (client_id, name) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX role_system_name_uq ON account.role (name) WHERE client_id IS NULL;

-- Superadmin kini bekerja di dalam rumah sakit yang dipilihnya dengan seluruh izin rumah sakit itu.
UPDATE account.role SET description = 'Pengelola platform: mengelola rumah sakit dan melihat status sistem. Di rumah sakit yang dipilihnya memegang semua izin.'
WHERE code = 'superadmin';
