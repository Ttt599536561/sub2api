-- The r7/r8 auto refund recalculates its cooldown from all automatic attempts.
-- Those binaries predate cadence_slot, so rebuild their refund using only the
-- attempts for which an old worker actually reserved daily budget.
CREATE INDEX IF NOT EXISTS channel_monitor_v2_legacy_last_attempt
    ON channel_monitor_v2_probe_attempts (started_at DESC)
    WHERE cadence_slot IS NULL AND NOT (status='abandoned' AND reason='not_dispatched');

CREATE FUNCTION channel_monitor_v2_refund_legacy_cooldown()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    day_start TIMESTAMPTZ := NEW.budget_date::timestamp AT TIME ZONE 'Asia/Shanghai';
BEGIN
    SELECT a.started_at + interval '14 minutes 24 seconds' INTO NEW.next_allowed_at
    FROM channel_monitor_v2_probe_attempts a
    WHERE a.cadence_slot IS NULL
      AND a.started_at >= day_start AND a.started_at < day_start + interval '24 hours'
      AND NOT (a.status='abandoned' AND a.reason='not_dispatched')
    ORDER BY a.started_at DESC LIMIT 1;
    RETURN NEW;
END;
$$;

-- An automatic refund explicitly writes next_allowed_at under the legacy
-- budget row lock. Manual refunds write only used_attempts. A reservation
-- increases used_attempts and keeps the timestamp supplied by the old binary.
CREATE TRIGGER channel_monitor_v2_refund_legacy_cooldown
    BEFORE UPDATE OF next_allowed_at ON channel_monitor_v2_probe_budget_days
    FOR EACH ROW WHEN (NEW.used_attempts < OLD.used_attempts)
    EXECUTE FUNCTION channel_monitor_v2_refund_legacy_cooldown();
