-- The migration runner wraps each migration in a single transaction. Take
-- writer locks before the backfill so a concurrent completion cannot be lost
-- or counted twice as the triggers become visible.
LOCK TABLE channel_monitor_v2_probe_attempts, channel_monitor_v2_manual_probe_attempts
    IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE channel_monitor_v2_probe_totals_1h (
    group_id BIGINT NOT NULL,
    bucket_start TIMESTAMPTZ NOT NULL,
    successes BIGINT NOT NULL CHECK (successes >= 0),
    failures BIGINT NOT NULL CHECK (failures >= 0),
    earliest_finish TIMESTAMPTZ NOT NULL,
    latest_finish TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (group_id, bucket_start)
);

INSERT INTO channel_monitor_v2_probe_totals_1h
SELECT group_id, date_trunc('hour', started_at, 'UTC'),
       count(*) FILTER (WHERE status='success'), count(*) FILTER (WHERE status='failure'), min(finished_at), max(finished_at)
FROM channel_monitor_v2_all_probe_attempts
WHERE status IN ('success','failure') AND started_at IS NOT NULL AND finished_at IS NOT NULL
GROUP BY 1,2;

CREATE FUNCTION channel_monitor_v2_update_probe_totals()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    old_bucket TIMESTAMPTZ;
BEGIN
    IF TG_OP <> 'INSERT' AND OLD.status IN ('success','failure')
       AND OLD.started_at IS NOT NULL AND OLD.finished_at IS NOT NULL THEN
        old_bucket := date_trunc('hour', OLD.started_at, 'UTC');
        UPDATE channel_monitor_v2_probe_totals_1h
        SET successes=successes-(OLD.status='success')::int, failures=failures-(OLD.status='failure')::int
        WHERE group_id=OLD.group_id AND bucket_start=old_bucket;
        -- The last raw row disappears when retention cascades its display
        -- round. Finish bounds may stay conservatively wide on partial deletion.
        DELETE FROM channel_monitor_v2_probe_totals_1h
        WHERE group_id=OLD.group_id AND bucket_start=old_bucket AND successes=0 AND failures=0;
    END IF;
    IF TG_OP <> 'DELETE' AND NEW.status IN ('success','failure')
       AND NEW.started_at IS NOT NULL AND NEW.finished_at IS NOT NULL THEN
        INSERT INTO channel_monitor_v2_probe_totals_1h AS h
            (group_id,bucket_start,successes,failures,earliest_finish,latest_finish)
        VALUES (NEW.group_id,date_trunc('hour',NEW.started_at,'UTC'),
                (NEW.status='success')::int,(NEW.status='failure')::int,NEW.finished_at,NEW.finished_at)
        ON CONFLICT (group_id,bucket_start) DO UPDATE
        SET successes=h.successes+EXCLUDED.successes, failures=h.failures+EXCLUDED.failures,
            earliest_finish=LEAST(h.earliest_finish,EXCLUDED.earliest_finish),
            latest_finish=GREATEST(h.latest_finish,EXCLUDED.latest_finish);
    END IF;
    RETURN NULL;
END;
$$;

-- Skip the running and queued hot paths entirely. A terminal transition,
-- historical correction or cascading deletion changes counts transactionally.
CREATE TRIGGER channel_monitor_v2_probe_totals_insert
    AFTER INSERT ON channel_monitor_v2_probe_attempts FOR EACH ROW
    WHEN (NEW.status IN ('success','failure')) EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
CREATE TRIGGER channel_monitor_v2_probe_totals_update
    AFTER UPDATE ON channel_monitor_v2_probe_attempts FOR EACH ROW
    WHEN (OLD.status IN ('success','failure') OR NEW.status IN ('success','failure'))
    EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
CREATE TRIGGER channel_monitor_v2_probe_totals_delete
    AFTER DELETE ON channel_monitor_v2_probe_attempts FOR EACH ROW
    WHEN (OLD.status IN ('success','failure')) EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
CREATE TRIGGER channel_monitor_v2_manual_totals_insert
    AFTER INSERT ON channel_monitor_v2_manual_probe_attempts FOR EACH ROW
    WHEN (NEW.status IN ('success','failure')) EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
CREATE TRIGGER channel_monitor_v2_manual_totals_update
    AFTER UPDATE ON channel_monitor_v2_manual_probe_attempts FOR EACH ROW
    WHEN (OLD.status IN ('success','failure') OR NEW.status IN ('success','failure'))
    EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
CREATE TRIGGER channel_monitor_v2_manual_totals_delete
    AFTER DELETE ON channel_monitor_v2_manual_probe_attempts FOR EACH ROW
    WHEN (OLD.status IN ('success','failure')) EXECUTE FUNCTION channel_monitor_v2_update_probe_totals();
