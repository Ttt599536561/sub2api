-- NULL means the previous complete traffic window has not been evaluated.
-- Store the decision with the immutable group round, including short rounds
-- created when the refresh interval changes.
ALTER TABLE channel_monitor_v2_display_rounds
    ADD COLUMN IF NOT EXISTS probe_plan_eligible BOOLEAN;

CREATE INDEX IF NOT EXISTS channel_monitor_v2_probe_unsent_retry
    ON channel_monitor_v2_probe_attempts (group_id, round_start, ordinal)
    WHERE status='abandoned' AND reason='not_dispatched' AND ordinal=cadence_slot;

-- Old binaries cannot identify a preflight that crashed before transport.
-- Only claims using the new dispatch fence opt in to proving this fact.
ALTER TABLE channel_monitor_v2_probe_attempts
    ADD COLUMN IF NOT EXISTS lease_fenced BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE channel_monitor_v2_probe_attempts ADD COLUMN IF NOT EXISTS plan_expires_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS channel_monitor_v2_pending_expiry ON channel_monitor_v2_probe_attempts(plan_expires_at)
    WHERE status='pending' AND plan_expires_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS channel_monitor_v2_unsent_lost ON channel_monitor_v2_probe_attempts(round_start)
    WHERE status='abandoned' AND reason='lost' AND lease_fenced AND account_id IS NULL;

-- The final transport gate uses this round's eligible demand, including a
-- shortened transition round. Manual probes do not consume this spacing.
ALTER TABLE channel_monitor_v2_probe_cadences
    ADD COLUMN IF NOT EXISTS min_gap_us BIGINT CHECK (min_gap_us > 0),
    ADD COLUMN IF NOT EXISTS last_transport_at TIMESTAMPTZ;
