-- Tabel kode resmi (ICD-10, KFA, LOINC, ICD-9-CM, KPTL) untuk pemetaan dan pencarian.
-- Butuh image PostgreSQL dengan pgvector (mis. pgvector/pgvector:pg16).
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS vector;

CREATE SCHEMA terminology;

CREATE TABLE terminology.system (
    id         integer     GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code       text        NOT NULL,
    version    text        NOT NULL,
    source_url text        NOT NULL,                              -- sumber resmi, wajib dicatat
    checksum   text,
    loaded_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT system_code_version_key UNIQUE (code, version),
    CONSTRAINT system_code_check CHECK (code IN ('ICD10','KFA','LOINC','ICD9CM','KPTL'))
);

CREATE TABLE terminology.code (
    id                 bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    system_id          integer NOT NULL REFERENCES terminology.system(id) ON DELETE CASCADE,
    code               text    NOT NULL,
    display            text    NOT NULL,
    display_normalized text    NOT NULL,                          -- lowercase, tanpa tanda baca
    search_text        text    NOT NULL DEFAULT '',               -- konteks + inklusi untuk full-text
    attrs              jsonb   NOT NULL DEFAULT '{}',
    embedding          vector(1024),                              -- bge-m3 = 1024 dimensi
    active             boolean NOT NULL DEFAULT true,
    CONSTRAINT code_system_code_key UNIQUE (system_id, code)
);
CREATE INDEX code_trgm_idx ON terminology.code USING gin (display_normalized gin_trgm_ops);
CREATE INDEX code_fts_idx  ON terminology.code USING gin (to_tsvector('simple', search_text));
CREATE INDEX code_vec_idx  ON terminology.code USING hnsw (embedding vector_cosine_ops);
