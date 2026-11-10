-- Sesi konsultasi dan seluruh turunannya: job pipeline, transkrip, ekstraksi, SOAP, saran kode, pengiriman ke SIMRS.
-- Tidak menyimpan nama/NIK pasien: hanya no_rawat (rujukan ke SIMRS).
CREATE SCHEMA consult;

CREATE TABLE consult.session (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id        uuid        NOT NULL REFERENCES tenant.client(id),
    user_id          uuid        NOT NULL REFERENCES account.users(id),
    no_rawat         text        NOT NULL,
    status           text        NOT NULL DEFAULT 'recording',
    consent_at       timestamptz NOT NULL,                        -- consent wajib tercatat sebelum rekam
    consent_by       text        NOT NULL,                        -- siapa yang mencatat consent
    consent_note     text,
    started_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    audio_deleted_at timestamptz,                                 -- bukti audio sudah dihapus
    created_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT session_status_check CHECK (status IN ('recording','processing','review','approved','submitted','failed','cancelled')),
    CONSTRAINT session_no_rawat_check CHECK (length(no_rawat) BETWEEN 1 AND 100)
);
CREATE INDEX session_lookup_idx ON consult.session (client_id, user_id, no_rawat);
CREATE INDEX session_user_created_idx ON consult.session (user_id, created_at DESC);
CREATE INDEX session_client_created_idx ON consult.session (client_id, created_at);

CREATE TABLE consult.job (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id   uuid        NOT NULL REFERENCES tenant.client(id),
    session_id  uuid        NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    kind        text        NOT NULL,
    status      text        NOT NULL DEFAULT 'queued',
    attempts    integer     NOT NULL DEFAULT 0,
    error_code  text,                                             -- kode saja, bukan isi transkrip
    created_at  timestamptz NOT NULL DEFAULT now(),
    started_at  timestamptz,
    finished_at timestamptz,
    CONSTRAINT job_kind_check   CHECK (kind IN ('stt','extract','validate','map_codes','soap')),
    CONSTRAINT job_status_check CHECK (status IN ('queued','running','succeeded','failed')),
    CONSTRAINT job_session_kind_key UNIQUE (session_id, kind)
);
CREATE INDEX job_queue_idx ON consult.job (created_at) WHERE kind = 'stt' AND status = 'queued';

CREATE TABLE consult.transcript (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id   uuid        NOT NULL REFERENCES tenant.client(id),
    session_id  uuid        NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    stt_model   text        NOT NULL,
    language    text,
    is_empty    boolean     NOT NULL DEFAULT false,               -- STT kosong -> isi manual
    purge_after timestamptz,                                      -- kebijakan retensi
    purged_at   timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX transcript_session_idx ON consult.transcript (session_id, created_at DESC);
CREATE INDEX transcript_purge_idx ON consult.transcript (purge_after) WHERE purged_at IS NULL;

CREATE TABLE consult.transcript_segment (
    id            bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transcript_id uuid    NOT NULL REFERENCES consult.transcript(id) ON DELETE CASCADE,
    idx           integer NOT NULL,
    start_ms      integer NOT NULL,
    end_ms        integer NOT NULL,
    speaker       text    NOT NULL,
    text          text    NOT NULL,                               -- SENSITIF: jangan di-log
    CONSTRAINT transcript_segment_idx_key    UNIQUE (transcript_id, idx),
    CONSTRAINT transcript_segment_time_check CHECK (start_ms >= 0 AND end_ms >= start_ms),
    CONSTRAINT transcript_segment_speaker_check CHECK (speaker IN ('dokter','pasien','tidak_diketahui'))
);

CREATE TABLE consult.extraction (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id      uuid        NOT NULL REFERENCES tenant.client(id),
    session_id     uuid        NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    transcript_id  uuid        NOT NULL REFERENCES consult.transcript(id),
    llm_model      text        NOT NULL,
    prompt_version text        NOT NULL,
    parse_attempts integer     NOT NULL DEFAULT 1,
    dropped_items  integer     NOT NULL DEFAULT 0,                -- butir yang dibuang parser
    manual_input   boolean     NOT NULL DEFAULT false,            -- JSON LLM rusak -> input manual
    low_quality    boolean     NOT NULL DEFAULT false,            -- banyak butir ditolak
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX extraction_session_idx ON consult.extraction (session_id, created_at DESC);

CREATE TABLE consult.extraction_item (
    id              uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    extraction_id   uuid    NOT NULL REFERENCES consult.extraction(id) ON DELETE CASCADE,
    seq             integer NOT NULL,                             -- urutan dari LLM, untuk tampilan stabil
    field           text    NOT NULL,                             -- keluhan_utama, obat, diagnosis, ...
    value           jsonb   NOT NULL,                             -- {teks, nama, dosis}
    status          text    NOT NULL,
    evidence        text    NOT NULL,                             -- kutipan persis dari transkrip
    segment_idxs    integer[] NOT NULL DEFAULT '{}',
    start_ms        integer NOT NULL DEFAULT 0,
    end_ms          integer NOT NULL DEFAULT 0,
    verdict         text,                                         -- diisi validator (kode, bukan LLM)
    verdict_reasons jsonb   NOT NULL DEFAULT '[]',
    CONSTRAINT extraction_item_status_check  CHECK (status IN ('dinyatakan_dokter','dilaporkan_pasien','dinegasi','direncanakan')),
    CONSTRAINT extraction_item_verdict_check CHECK (verdict IS NULL OR verdict IN ('diterima','ditandai','ditolak')),
    CONSTRAINT extraction_item_seq_key       UNIQUE (extraction_id, seq)
);

CREATE TABLE consult.missed_item (                                -- sebutan di transkrip yang tak tertutup butir mana pun
    id            uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    extraction_id uuid    NOT NULL REFERENCES consult.extraction(id) ON DELETE CASCADE,
    kind          text    NOT NULL,                               -- obat | angka_satuan | istilah_vocab
    mention       text    NOT NULL,
    start_ms      integer NOT NULL,
    end_ms        integer NOT NULL
);
CREATE INDEX missed_item_extraction_idx ON consult.missed_item (extraction_id, start_ms);

CREATE TABLE consult.soap_note (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id   uuid        NOT NULL REFERENCES tenant.client(id),
    session_id  uuid        NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    version     integer     NOT NULL,
    source      text        NOT NULL,                             -- versi AI vs versi dokter
    created_by  uuid        REFERENCES account.users(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    approved_by uuid        REFERENCES account.users(id),
    approved_at timestamptz,
    CONSTRAINT soap_note_version_key  UNIQUE (session_id, version),
    CONSTRAINT soap_note_source_check CHECK (source IN ('ai','dokter')),
    CONSTRAINT soap_note_approval_check CHECK ((approved_by IS NULL) = (approved_at IS NULL)),
    CONSTRAINT soap_note_ai_unapproved_check CHECK (source = 'dokter' OR approved_at IS NULL)   -- versi AI murni tak bisa disetujui
);

CREATE TABLE consult.soap_sentence (
    id                uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    soap_id           uuid    NOT NULL REFERENCES consult.soap_note(id) ON DELETE CASCADE,
    section           char(1) NOT NULL,
    idx               integer NOT NULL,
    text              text    NOT NULL,
    evidence_item_ids uuid[]  NOT NULL DEFAULT '{}',              -- tautan ke butir ekstraksi -> kutipan
    is_ai_suspicion   boolean NOT NULL DEFAULT false,             -- dugaan AI, dipisah & berlabel
    flagged           boolean NOT NULL DEFAULT false,
    origin            text    NOT NULL DEFAULT 'ai',
    ai_text           text,                                       -- teks asli AI bila kalimat diedit dokter
    CONSTRAINT soap_sentence_idx_key       UNIQUE (soap_id, section, idx),
    CONSTRAINT soap_sentence_section_check CHECK (section IN ('S','O','A','P')),
    CONSTRAINT soap_sentence_origin_check  CHECK (origin IN ('ai','dokter_edit','dokter_baru'))
);

CREATE TABLE consult.code_suggestion (
    id             uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id      uuid    NOT NULL REFERENCES tenant.client(id),
    session_id     uuid    NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    item_id        uuid    NOT NULL REFERENCES consult.extraction_item(id) ON DELETE CASCADE,
    system         text    NOT NULL,
    system_version text,
    candidates     jsonb   NOT NULL DEFAULT '[]',
    suggested_code text,
    suggested_display text,
    confidence     real,
    state          text    NOT NULL,
    reason         text,
    final_code     text,
    final_display  text,
    decided_by     uuid    REFERENCES account.users(id),
    decided_at     timestamptz,
    CONSTRAINT code_suggestion_item_system_key UNIQUE (item_id, system),
    CONSTRAINT code_suggestion_system_check     CHECK (system IN ('ICD10','KFA','LOINC','ICD9CM','KPTL')),
    CONSTRAINT code_suggestion_confidence_check CHECK (confidence IS NULL OR confidence BETWEEN 0 AND 1),
    CONSTRAINT code_suggestion_state_check      CHECK (state IN ('saran','terisi','kosong','dipilih_dokter'))
);
CREATE INDEX code_suggestion_session_idx ON consult.code_suggestion (session_id);

CREATE TABLE consult.submission (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id     uuid        NOT NULL REFERENCES tenant.client(id),
    session_id    uuid        NOT NULL REFERENCES consult.session(id),
    soap_id       uuid        NOT NULL REFERENCES consult.soap_note(id),
    adapter       text        NOT NULL,
    status        text        NOT NULL,
    response_code integer,
    error_code    text,
    submitted_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT submission_status_check CHECK (status IN ('pending','succeeded','failed'))
);
CREATE INDEX submission_session_idx ON consult.submission (session_id);
CREATE INDEX submission_client_idx  ON consult.submission (client_id, submitted_at DESC);

-- Penjaga: hanya SOAP yang sudah disetujui dokter yang boleh dikirim ke SIMRS.
CREATE FUNCTION consult.enforce_approved_before_submit() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM consult.soap_note WHERE id = NEW.soap_id AND approved_at IS NOT NULL) THEN
        RAISE EXCEPTION 'SOAP % belum disetujui dokter', NEW.soap_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'submission_requires_approval';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER submission_guard BEFORE INSERT ON consult.submission
    FOR EACH ROW EXECUTE FUNCTION consult.enforce_approved_before_submit();

-- Outbox webhook: dikirim worker dengan percobaan ulang (restart server tidak menghilangkan notifikasi).
CREATE TABLE consult.webhook_delivery (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id   uuid        NOT NULL REFERENCES tenant.client(id),
    session_id  uuid        NOT NULL REFERENCES consult.session(id) ON DELETE CASCADE,
    event       text        NOT NULL,
    attempts    integer     NOT NULL DEFAULT 0,
    next_at     timestamptz NOT NULL DEFAULT now(),
    state       text        NOT NULL DEFAULT 'pending',
    last_error  text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT webhook_delivery_state_check CHECK (state IN ('pending','sent','failed'))
);
CREATE INDEX webhook_delivery_pending_idx ON consult.webhook_delivery (next_at) WHERE state = 'pending';
