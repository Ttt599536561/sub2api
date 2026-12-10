-- A cleanup snapshot needs the insertion xid, not the mutable system xmin.
-- Constant defaults install both columns on old rows without rewriting them.
ALTER TABLE ops_error_logs
    ADD COLUMN retention_insert_xid xid8 NOT NULL DEFAULT '0'::xid8,
    ADD COLUMN retention_insert_boot timestamptz NOT NULL DEFAULT '-infinity'::timestamptz;
ALTER TABLE ops_error_logs
    ALTER COLUMN retention_insert_xid SET DEFAULT pg_current_xact_id(),
    ALTER COLUMN retention_insert_boot SET DEFAULT pg_postmaster_start_time();

-- Ordinary ingestion uses the defaults. Data-only imports, including COPY,
-- may explicitly supply another database's stamps. Retag them on insertion.
-- In a full pg_dump restore COPY precedes trigger creation; a different
-- postmaster start identifies those already-restored rows as historical.
CREATE FUNCTION stamp_ops_error_insertion() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.retention_insert_xid := pg_current_xact_id();
    NEW.retention_insert_boot := pg_postmaster_start_time();
    RETURN NEW;
END;
$$;
CREATE TRIGGER stamp_ops_error_insertion BEFORE INSERT ON ops_error_logs FOR EACH ROW
WHEN (NEW.retention_insert_xid IS DISTINCT FROM pg_current_xact_id()
   OR NEW.retention_insert_boot IS DISTINCT FROM pg_postmaster_start_time())
EXECUTE FUNCTION stamp_ops_error_insertion();
ALTER TABLE ops_error_logs ENABLE ALWAYS TRIGGER stamp_ops_error_insertion;
