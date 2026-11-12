-- Antrean memuat data kunjungan pasien: down ditolak bila sudah ada isinya, supaya tidak hilang karena migrasi.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM visit.entry) THEN
        RAISE EXCEPTION 'visit.entry berisi data kunjungan: migrasi down ditolak. Arsipkan tabel secara manual terlebih dahulu.';
    END IF;
END
$$;
UPDATE tenant.client SET simrs_adapter = 'mock' WHERE simrs_adapter = 'internal';
ALTER TABLE tenant.client ALTER COLUMN simrs_adapter SET DEFAULT 'mock';
DROP SCHEMA visit CASCADE;
ALTER TABLE account.users DROP CONSTRAINT users_id_client_key;
