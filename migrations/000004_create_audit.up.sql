-- Audit log append-only. Tanpa FK ke tabel lain: catatan harus tetap utuh walau RS/pengguna/sesi berubah atau dihapus.
CREATE SCHEMA audit;

CREATE TABLE audit.audit_log (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ts         timestamptz NOT NULL DEFAULT now(),
    client_id  uuid,
    actor_type text        NOT NULL,
    actor_id   text,
    session_id uuid,
    action     text        NOT NULL,
    entity     text,
    entity_id  text,
    before     jsonb,                                             -- metadata saja: tidak boleh berisi isi transkrip
    after      jsonb,
    ip         inet,
    CONSTRAINT audit_log_actor_type_check CHECK (actor_type IN ('user','api_client','system','ai'))
);
CREATE INDEX audit_log_session_idx ON audit.audit_log (session_id, id);
CREATE INDEX audit_log_client_idx  ON audit.audit_log (client_id, id DESC);

CREATE FUNCTION audit.forbid_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit.audit_log bersifat append-only: % ditolak', TG_OP USING ERRCODE = 'insufficient_privilege';
END;
$$;
CREATE TRIGGER audit_log_no_update_delete BEFORE UPDATE OR DELETE ON audit.audit_log
    FOR EACH ROW EXECUTE FUNCTION audit.forbid_mutation();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit.forbid_mutation();
