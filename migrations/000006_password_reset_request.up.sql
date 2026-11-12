-- Permintaan reset kata sandi dari halaman login. Sengaja TANPA token dan TANPA tautan: pemohon hanya menitipkan
-- permintaan; admin RS (atau superadmin) memverifikasi identitasnya di luar sistem lalu menyetujui atau menolak.
-- Tidak ada rahasia yang dikirim ke pemohon. Yang disimpan hanya siapa dan kapan; kata sandi sementara tidak pernah
-- masuk tabel ini.
CREATE TABLE account.password_reset_request (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       uuid        NOT NULL REFERENCES account.users(id) ON DELETE CASCADE,
    status        text        NOT NULL DEFAULT 'pending',
    requested_at  timestamptz NOT NULL DEFAULT now(),
    decided_at    timestamptz,
    decided_by    uuid        REFERENCES account.users(id) ON DELETE SET NULL,
    decision_note text,
    CONSTRAINT password_reset_request_status_check  CHECK (status IN ('pending', 'approved', 'rejected')),
    CONSTRAINT password_reset_request_decided_check CHECK ((status = 'pending') = (decided_at IS NULL)),
    CONSTRAINT password_reset_request_note_check    CHECK (decision_note IS NULL OR length(btrim(decision_note)) BETWEEN 3 AND 200),
    CONSTRAINT password_reset_request_reject_check  CHECK (status <> 'rejected' OR decision_note IS NOT NULL)
);
-- Satu permintaan tertunda per akun: menekan tombol berulang kali tidak menumpuk baris dan daftar admin tidak bisa dibanjiri.
CREATE UNIQUE INDEX password_reset_request_one_pending_uq ON account.password_reset_request (user_id) WHERE status = 'pending';
CREATE INDEX password_reset_request_user_idx ON account.password_reset_request (user_id, requested_at DESC);
