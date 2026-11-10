-- Audit log append-only: down ditolak bila sudah ada catatan, supaya jejak tidak hilang karena migrasi.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM audit.audit_log) THEN
        RAISE EXCEPTION 'audit.audit_log berisi catatan: migrasi down ditolak. Arsipkan tabel secara manual terlebih dahulu.';
    END IF;
END
$$;
DROP SCHEMA audit CASCADE;
