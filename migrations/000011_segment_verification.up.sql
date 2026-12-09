ALTER TABLE consult.transcript_segment ADD COLUMN audio_review text CHECK(audio_review IN ('verified','confirm')), ADD COLUMN alternate_text text;
