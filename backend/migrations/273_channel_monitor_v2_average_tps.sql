-- Snapshot the same closed-period traffic decision for every slot and retry.
-- Rounds planned by an older worker keep the default short probe.
ALTER TABLE channel_monitor_v2_display_rounds
    ADD COLUMN previous_period_empty BOOLEAN NOT NULL DEFAULT FALSE;

-- Older attempts have no measured upstream usage or transport duration.
ALTER TABLE channel_monitor_v2_probe_attempts
    ADD COLUMN output_tokens BIGINT,
    ADD COLUMN duration_ms NUMERIC(20,6);

CREATE INDEX channel_monitor_v2_attempts_tps
    ON channel_monitor_v2_probe_attempts (group_id, started_at)
    INCLUDE (finished_at, output_tokens, duration_ms)
    WHERE status = 'success' AND output_tokens > 0 AND duration_ms > 0;
