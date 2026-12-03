-- Each replica uses the same start once the previous complete period has
-- finished aggregating. The immutable configuration version identifies the plan.
CREATE TABLE IF NOT EXISTS channel_monitor_v2_probe_cadences (
    config_version INTEGER NOT NULL,
    round_start TIMESTAMPTZ NOT NULL,
    ready_at TIMESTAMPTZ NOT NULL CHECK (ready_at >= round_start),
    next_rank INTEGER NOT NULL DEFAULT 0 CHECK (next_rank >= 0),
    anchor_rank INTEGER NOT NULL DEFAULT 0 CHECK (anchor_rank >= 0 AND anchor_rank <= next_rank),
    anchor_at TIMESTAMPTZ CHECK (anchor_at >= ready_at),
    PRIMARY KEY (config_version, round_start)
);
CREATE INDEX IF NOT EXISTS channel_monitor_v2_probe_cadences_expiry
    ON channel_monitor_v2_probe_cadences (round_start);

ALTER TABLE channel_monitor_v2_probe_attempts
    ADD COLUMN IF NOT EXISTS cadence_slot INTEGER CHECK (cadence_slot BETWEEN 1 AND 60);

-- An ordinal identifies the attempt. A slot identifies its intended place in the
-- round. Only an attempt known never to have reached the upstream may be retried.
CREATE UNIQUE INDEX IF NOT EXISTS channel_monitor_v2_active_cadence_slot
    ON channel_monitor_v2_probe_attempts (group_id, round_start, cadence_slot)
    WHERE cadence_slot IS NOT NULL AND NOT (status='abandoned' AND reason='not_dispatched');

-- Keep the r7/r8 guard for old-style automatic inserts. New workers coordinate
-- through slots and the same scheduler transaction lock, not the legacy quota.
DROP TRIGGER IF EXISTS channel_monitor_v2_guard_legacy_claim ON channel_monitor_v2_probe_attempts;
CREATE TRIGGER channel_monitor_v2_guard_legacy_claim
    BEFORE INSERT ON channel_monitor_v2_probe_attempts FOR EACH ROW
    WHEN (NEW.status='running' AND NEW.cadence_slot IS NULL)
    EXECUTE FUNCTION channel_monitor_v2_guard_legacy_probe_claim();

-- During a rolling update an older worker can still ask to claim work. Once
-- a new worker takes ownership of the round, suppress any further legacy
-- insertion for that group. The old binary only charges successful inserts.
CREATE OR REPLACE FUNCTION channel_monitor_v2_skip_claimed_cadence()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM channel_monitor_v2_display_rounds r
        JOIN channel_monitor_v2_config cfg ON cfg.id=1 AND cfg.version=r.config_version
        JOIN channel_monitor_v2_probe_cadences c ON c.config_version=r.config_version
          AND c.round_start=date_bin(cfg.refresh_interval_seconds * interval '1 second',
                                     r.round_start, timestamptz '2000-01-01 00:00:00+00')
        WHERE r.group_id=NEW.group_id AND r.round_start=NEW.round_start
          AND NOT EXISTS (SELECT 1 FROM channel_monitor_v2_probe_attempts legacy_attempt
                          WHERE legacy_attempt.group_id=r.group_id AND legacy_attempt.round_start=r.round_start
                            AND legacy_attempt.cadence_slot IS NULL)
    ) THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS channel_monitor_v2_skip_claimed_cadence ON channel_monitor_v2_probe_attempts;
CREATE TRIGGER channel_monitor_v2_skip_claimed_cadence
    BEFORE INSERT ON channel_monitor_v2_probe_attempts FOR EACH ROW
    WHEN (NEW.status='running' AND NEW.cadence_slot IS NULL)
    EXECUTE FUNCTION channel_monitor_v2_skip_claimed_cadence();
