CREATE TABLE IF NOT EXISTS channel_monitor_v2_display_rounds (
    group_id BIGINT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    round_start TIMESTAMPTZ NOT NULL,
    round_end TIMESTAMPTZ NOT NULL CHECK (round_end > round_start),
    config_version BIGINT NOT NULL,
    minimum_real_requests BIGINT NOT NULL CHECK (minimum_real_requests >= 1),
    probes_per_round INTEGER NOT NULL CHECK (probes_per_round BETWEEN 1 AND 60),
    cache_tenths INTEGER NOT NULL CHECK (cache_tenths BETWEEN 0 AND 1000),
    ttft_ms INTEGER NOT NULL CHECK (ttft_ms >= 0),
    probe_model TEXT NOT NULL,
    PRIMARY KEY (group_id, round_start)
);
CREATE INDEX IF NOT EXISTS channel_monitor_v2_round_expiry ON channel_monitor_v2_display_rounds(round_end);
CREATE TABLE IF NOT EXISTS channel_monitor_v2_probe_attempts (
    group_id BIGINT NOT NULL,
    round_start TIMESTAMPTZ NOT NULL,
    -- Unsent reservations do not consume the round quota but retain their ordinals.
    ordinal INTEGER NOT NULL CHECK (ordinal >= 1),
    planned_at TIMESTAMPTZ NOT NULL,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','success','failure','abandoned')),
    reason TEXT NOT NULL DEFAULT '',
    account_id BIGINT,
    PRIMARY KEY (group_id, round_start, ordinal),
    FOREIGN KEY (group_id, round_start) REFERENCES channel_monitor_v2_display_rounds(group_id, round_start) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS channel_monitor_v2_attempts_due ON channel_monitor_v2_probe_attempts(planned_at)
    WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS channel_monitor_v2_attempts_running ON channel_monitor_v2_probe_attempts(started_at)
    WHERE status = 'running';
CREATE INDEX IF NOT EXISTS channel_monitor_v2_attempts_completed ON channel_monitor_v2_probe_attempts(group_id, started_at)
    WHERE status IN ('success','failure');

-- One row per Shanghai calendar day. Reservations are atomic and shared by all app replicas.
CREATE TABLE IF NOT EXISTS channel_monitor_v2_probe_budget_days (
    budget_date DATE PRIMARY KEY,
    used_attempts INTEGER NOT NULL DEFAULT 0 CHECK (used_attempts BETWEEN 0 AND 100),
    next_allowed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);