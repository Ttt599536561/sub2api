-- Keep the r7 attempts table and its ordinals exclusively automatic. The
-- previous application may still be claiming and refunding during a rollout.
CREATE TABLE IF NOT EXISTS channel_monitor_v2_manual_probe_attempts (
    group_id BIGINT NOT NULL,
    round_start TIMESTAMPTZ NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 1),
    planned_at TIMESTAMPTZ NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ,
    status TEXT NOT NULL CHECK (status IN ('running','success','failure','abandoned')),
    reason TEXT NOT NULL DEFAULT '',
    account_id BIGINT,
    manual_actor TEXT NOT NULL,
    manual_key_hash TEXT NOT NULL,
    manual_config_version INTEGER NOT NULL CHECK (manual_config_version > 0),
    PRIMARY KEY (group_id, round_start, ordinal),
    UNIQUE (manual_actor, manual_key_hash),
    FOREIGN KEY (group_id, round_start) REFERENCES channel_monitor_v2_display_rounds(group_id, round_start) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS channel_monitor_v2_manual_attempts_running
    ON channel_monitor_v2_manual_probe_attempts(started_at) WHERE status='running';
CREATE INDEX IF NOT EXISTS channel_monitor_v2_manual_attempts_completed
    ON channel_monitor_v2_manual_probe_attempts(group_id, started_at) WHERE status IN ('success','failure');

CREATE OR REPLACE VIEW channel_monitor_v2_all_probe_attempts AS
SELECT group_id, round_start, ordinal, planned_at, started_at, finished_at, status, reason, account_id, 'auto'::text AS source
FROM channel_monitor_v2_probe_attempts
UNION ALL
SELECT group_id, round_start, ordinal, planned_at, started_at, finished_at, status, reason, account_id, 'manual'::text AS source
FROM channel_monitor_v2_manual_probe_attempts;

-- Both schedulers hold advisory transaction lock 194026701. The r7 scheduler
-- reserves budget only when its INSERT affects a row. Its candidate search
-- cannot see an in-flight manual probe, so veto just that unsafe insertion.
CREATE OR REPLACE FUNCTION channel_monitor_v2_guard_legacy_probe_claim()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM channel_monitor_v2_manual_probe_attempts WHERE status='running'
                   AND started_at >= NEW.started_at - INTERVAL '45 seconds') THEN
        RETURN NEW;
    END IF;

    -- With only r7 running, expired manual leases cannot block new work.
    -- Do not lock a manual result row here: r7 already owns the budget row.
    IF EXISTS (SELECT 1 FROM channel_monitor_v2_manual_probe_attempts WHERE status='running'
               AND group_id=NEW.group_id AND started_at >= NEW.started_at - INTERVAL '45 seconds')
       OR (SELECT COUNT(*) FROM channel_monitor_v2_all_probe_attempts
           WHERE status='running' AND (source='auto' OR started_at >= NEW.started_at - INTERVAL '45 seconds')) >= 4 THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS channel_monitor_v2_guard_legacy_claim ON channel_monitor_v2_probe_attempts;
CREATE TRIGGER channel_monitor_v2_guard_legacy_claim
    BEFORE INSERT ON channel_monitor_v2_probe_attempts FOR EACH ROW WHEN (NEW.status='running')
    EXECUTE FUNCTION channel_monitor_v2_guard_legacy_probe_claim();
