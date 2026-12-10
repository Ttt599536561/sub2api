-- Install the writers and seed the last 32 days in the same transaction.
-- No writer may race the initial scan; plain SELECTs remain available.
LOCK TABLE usage_logs, channel_monitor_v2_display_rounds, channel_monitor_v2_probe_attempts
    IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE channel_monitor_v2_tps_1h (
    group_id bigint NOT NULL,
    bucket_start timestamptz NOT NULL,
    source text NOT NULL CHECK (source IN ('usage','probe')),
    account_id bigint NOT NULL,
    model text NOT NULL,
    rate_sum numeric NOT NULL,
    sample_count bigint NOT NULL CHECK (sample_count >= 0),
    latest_finish timestamptz NOT NULL,
    PRIMARY KEY (group_id, bucket_start, source, account_id, model)
);
CREATE INDEX channel_monitor_v2_tps_1h_expiry ON channel_monitor_v2_tps_1h(bucket_start);

-- Rate and eligibility mirror usageOutputTPSSQL / usageOutputTPSEligibleSQL.
-- Keep rates unrounded. A NULL return means there is no sample.
CREATE FUNCTION channel_monitor_v2_usage_rate(ul usage_logs) RETURNS numeric
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN ul.group_id IS NOT NULL AND ul.output_tokens > 0 AND ul.duration_ms > 0
        AND ul.image_count = 0 AND ul.image_output_tokens = 0
        AND coalesce(ul.billing_mode,'') <> 'image' AND ul.request_type IN (1,2,3,4)
        THEN ul.output_tokens * 1000.0 / ul.duration_ms END
$$;
CREATE FUNCTION channel_monitor_v2_probe_rate(p channel_monitor_v2_probe_attempts) RETURNS numeric
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN p.status='success' AND p.output_tokens > 0 AND p.duration_ms > 0
        AND p.started_at IS NOT NULL AND p.finished_at IS NOT NULL
        THEN p.output_tokens * 1000.0 / p.duration_ms END
$$;

INSERT INTO channel_monitor_v2_tps_1h
SELECT ul.group_id, date_trunc('hour',ul.created_at,'UTC'), 'usage', coalesce(ul.account_id,0),
       coalesce(nullif(trim(ul.requested_model),''),nullif(trim(ul.model),''),'unknown'),
       sum(channel_monitor_v2_usage_rate(ul)), count(*), max(ul.created_at)
FROM usage_logs ul
WHERE ul.created_at >= date_trunc('hour',now(),'UTC') - interval '32 days'
  AND channel_monitor_v2_usage_rate(ul) IS NOT NULL
GROUP BY 1,2,4,5;

INSERT INTO channel_monitor_v2_tps_1h
SELECT p.group_id, date_trunc('hour',p.started_at,'UTC'), 'probe', coalesce(p.account_id,0),
       r.probe_model, sum(channel_monitor_v2_probe_rate(p)), count(*), max(p.finished_at)
FROM channel_monitor_v2_probe_attempts p
JOIN channel_monitor_v2_display_rounds r USING (group_id,round_start)
WHERE p.started_at >= date_trunc('hour',now(),'UTC') - interval '32 days'
  AND channel_monitor_v2_probe_rate(p) IS NOT NULL
GROUP BY 1,2,4,5;

-- ALTER/DELETE can remove the last sample for a dimension. An old upper
-- bound on finish time after a correction is conservative: the reader checks
-- raw samples for that hour when the requested cutoff falls before the bound.
CREATE FUNCTION channel_monitor_v2_adjust_tps(gid bigint, at_time timestamptz, kind text, aid bigint,
    model_name text, rate numeric, delta integer, finished timestamptz) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    bucket timestamptz := date_trunc('hour',at_time,'UTC');
BEGIN
    IF rate IS NULL OR model_name IS NULL OR bucket < date_trunc('hour',statement_timestamp(),'UTC') - interval '32 days' THEN
        RETURN;
    END IF;
    IF delta < 0 THEN
        UPDATE channel_monitor_v2_tps_1h h SET rate_sum=h.rate_sum-rate, sample_count=h.sample_count-1
        WHERE (h.group_id,h.bucket_start,h.source,h.account_id,h.model)=(gid,bucket,kind,coalesce(aid,0),model_name);
        DELETE FROM channel_monitor_v2_tps_1h h WHERE h.sample_count=0
          AND (h.group_id,h.bucket_start,h.source,h.account_id,h.model)=(gid,bucket,kind,coalesce(aid,0),model_name);
    ELSE
        INSERT INTO channel_monitor_v2_tps_1h AS h
        VALUES (gid,bucket,kind,coalesce(aid,0),model_name,rate,1,finished)
        ON CONFLICT (group_id,bucket_start,source,account_id,model) DO UPDATE
        SET rate_sum=h.rate_sum+excluded.rate_sum, sample_count=h.sample_count+1,
            latest_finish=greatest(h.latest_finish,excluded.latest_finish);
    END IF;
END;
$$;

CREATE FUNCTION channel_monitor_v2_usage_tps_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Scheduled retention removes raw history after archiving it. Ordinary
    -- record deletion (including FK cascades) and corrections change history.
    IF TG_OP='DELETE' AND EXISTS (SELECT FROM usage_group_rollup_state
        WHERE id=1 AND OLD.created_at < expired_before) THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'INSERT' THEN
        PERFORM channel_monitor_v2_adjust_tps(OLD.group_id,OLD.created_at,'usage',OLD.account_id,
            coalesce(nullif(trim(OLD.requested_model),''),nullif(trim(OLD.model),''),'unknown'),
            channel_monitor_v2_usage_rate(OLD::usage_logs),-1,OLD.created_at);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        PERFORM channel_monitor_v2_adjust_tps(NEW.group_id,NEW.created_at,'usage',NEW.account_id,
            coalesce(nullif(trim(NEW.requested_model),''),nullif(trim(NEW.model),''),'unknown'),
            channel_monitor_v2_usage_rate(NEW::usage_logs),1,NEW.created_at);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER channel_monitor_v2_usage_tps_update AFTER UPDATE OF group_id,created_at,account_id,
    requested_model,model,request_type,image_count,image_output_tokens,billing_mode,duration_ms,output_tokens
    ON usage_logs FOR EACH ROW EXECUTE FUNCTION channel_monitor_v2_usage_tps_change();
CREATE TRIGGER channel_monitor_v2_usage_tps_delete AFTER DELETE ON usage_logs FOR EACH ROW
    WHEN (OLD.output_tokens>0 AND OLD.duration_ms>0) EXECUTE FUNCTION channel_monitor_v2_usage_tps_change();

-- One upsert per distinct dimension in a batch, with stable lock order.
CREATE FUNCTION channel_monitor_v2_usage_tps_insert_batch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO channel_monitor_v2_tps_1h AS h
    SELECT ul.group_id,date_trunc('hour',ul.created_at,'UTC'),'usage',coalesce(ul.account_id,0),
           coalesce(nullif(trim(ul.requested_model),''),nullif(trim(ul.model),''),'unknown'),
           sum(channel_monitor_v2_usage_rate(ul::usage_logs)),count(*),max(ul.created_at)
    FROM new_usage ul
    WHERE ul.created_at >= date_trunc('hour',statement_timestamp(),'UTC') - interval '32 days'
      AND channel_monitor_v2_usage_rate(ul::usage_logs) IS NOT NULL
    GROUP BY 1,2,4,5 ORDER BY 1,2,4,5
    ON CONFLICT (group_id,bucket_start,source,account_id,model) DO UPDATE
    SET rate_sum=h.rate_sum+excluded.rate_sum,sample_count=h.sample_count+excluded.sample_count,
        latest_finish=greatest(h.latest_finish,excluded.latest_finish);
    RETURN NULL;
END;
$$;
DO $$
BEGIN
    IF EXISTS (SELECT FROM pg_partitioned_table WHERE partrelid='usage_logs'::regclass) THEN
        -- Parent statement triggers miss writes targeted at individual leaf
        -- tables. A row trigger also propagates to future monthly partitions.
        CREATE TRIGGER channel_monitor_v2_usage_tps_insert AFTER INSERT ON usage_logs FOR EACH ROW
        WHEN (NEW.output_tokens>0 AND NEW.duration_ms>0) EXECUTE FUNCTION channel_monitor_v2_usage_tps_change();
    ELSE
        CREATE TRIGGER channel_monitor_v2_usage_tps_insert AFTER INSERT ON usage_logs
        REFERENCING NEW TABLE AS new_usage FOR EACH STATEMENT EXECUTE FUNCTION channel_monitor_v2_usage_tps_insert_batch();
    END IF;
END;
$$;

CREATE FUNCTION channel_monitor_v2_probe_tps_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    probe_model_name text;
BEGIN
    -- Fence a concurrent round deletion or model correction. One of the
    -- changes completes first and both aggregates observe the same model.
    IF TG_OP <> 'INSERT' AND channel_monitor_v2_probe_rate(OLD) IS NOT NULL THEN
        SELECT r.probe_model INTO probe_model_name FROM channel_monitor_v2_display_rounds r
        WHERE r.group_id=OLD.group_id AND r.round_start=OLD.round_start FOR SHARE;
        PERFORM channel_monitor_v2_adjust_tps(OLD.group_id,OLD.started_at,'probe',OLD.account_id,probe_model_name,
            channel_monitor_v2_probe_rate(OLD),-1,OLD.finished_at);
    END IF;
    IF TG_OP <> 'DELETE' AND channel_monitor_v2_probe_rate(NEW) IS NOT NULL THEN
        SELECT r.probe_model INTO probe_model_name FROM channel_monitor_v2_display_rounds r
        WHERE r.group_id=NEW.group_id AND r.round_start=NEW.round_start FOR SHARE;
        PERFORM channel_monitor_v2_adjust_tps(NEW.group_id,NEW.started_at,'probe',NEW.account_id,probe_model_name,
            channel_monitor_v2_probe_rate(NEW),1,NEW.finished_at);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER channel_monitor_v2_probe_tps_insert AFTER INSERT ON channel_monitor_v2_probe_attempts
FOR EACH ROW WHEN (NEW.status='success') EXECUTE FUNCTION channel_monitor_v2_probe_tps_change();
CREATE TRIGGER channel_monitor_v2_probe_tps_update AFTER UPDATE ON channel_monitor_v2_probe_attempts
FOR EACH ROW WHEN (OLD.status='success' OR NEW.status='success') EXECUTE FUNCTION channel_monitor_v2_probe_tps_change();
CREATE TRIGGER channel_monitor_v2_probe_tps_delete AFTER DELETE ON channel_monitor_v2_probe_attempts
FOR EACH ROW WHEN (OLD.status='success') EXECUTE FUNCTION channel_monitor_v2_probe_tps_change();

-- The round is no longer visible to the child trigger during a cascading
-- delete. Remove its contributions while the old round/model is still known.
CREATE FUNCTION channel_monitor_v2_round_tps_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    p channel_monitor_v2_probe_attempts%ROWTYPE;
BEGIN
    FOR p IN SELECT * FROM channel_monitor_v2_probe_attempts a
        WHERE a.group_id=OLD.group_id AND a.round_start=OLD.round_start
          AND channel_monitor_v2_probe_rate(a) IS NOT NULL
    LOOP
        PERFORM channel_monitor_v2_adjust_tps(p.group_id,p.started_at,'probe',p.account_id,OLD.probe_model,
            channel_monitor_v2_probe_rate(p),-1,p.finished_at);
        IF TG_OP='UPDATE' THEN
            PERFORM channel_monitor_v2_adjust_tps(p.group_id,p.started_at,'probe',p.account_id,NEW.probe_model,
                channel_monitor_v2_probe_rate(p),1,p.finished_at);
        END IF;
    END LOOP;
    RETURN OLD;
END;
$$;
CREATE TRIGGER channel_monitor_v2_round_tps_delete BEFORE DELETE ON channel_monitor_v2_display_rounds
FOR EACH ROW EXECUTE FUNCTION channel_monitor_v2_round_tps_change();
CREATE TRIGGER channel_monitor_v2_round_tps_model AFTER UPDATE OF probe_model ON channel_monitor_v2_display_rounds
FOR EACH ROW WHEN (NEW.probe_model IS DISTINCT FROM OLD.probe_model) EXECUTE FUNCTION channel_monitor_v2_round_tps_change();
