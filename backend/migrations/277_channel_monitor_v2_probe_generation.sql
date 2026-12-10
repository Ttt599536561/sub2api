-- The public version remains the optimistic lock for every edit. Existing
-- rounds and reservations already carry the version that created them.
ALTER TABLE channel_monitor_v2_config ADD COLUMN probe_generation integer;
UPDATE channel_monitor_v2_config SET probe_generation = version;
ALTER TABLE channel_monitor_v2_config ALTER COLUMN probe_generation SET NOT NULL;

-- An old editor could have saved a future numeric group ID. Remove keys
-- that no longer identify an existing group; retain settings for existing rows.
-- The singleton config row is locked by the migration above.
WITH orphaned AS (
    SELECT c.id, array_agg(ids.key) AS keys
    FROM channel_monitor_v2_config c
    CROSS JOIN LATERAL jsonb_object_keys(c.tps_reference_ranges) ids(key)
    WHERE NOT EXISTS (SELECT FROM groups g WHERE g.id = ids.key::bigint)
    GROUP BY c.id
)
UPDATE channel_monitor_v2_config c
SET tps_reference_ranges = c.tps_reference_ranges - orphaned.keys, version = c.version + 1
FROM orphaned WHERE c.id = orphaned.id;

CREATE FUNCTION channel_monitor_v2_config_before_write() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    previous_ranges jsonb := '{}'::jsonb;
    invalid_id text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.probe_generation := NEW.version;
    ELSE
        previous_ranges := OLD.tps_reference_ranges;
        -- Array order is irrelevant; a range save can normalize the order of
        -- previously stored monitoring platforms or groups.
        IF NEW.enabled IS DISTINCT FROM OLD.enabled
            OR NEW.refresh_interval_seconds IS DISTINCT FROM OLD.refresh_interval_seconds
            OR NOT (NEW.platforms @> OLD.platforms AND OLD.platforms @> NEW.platforms)
            OR NOT (NEW.group_ids @> OLD.group_ids AND OLD.group_ids @> NEW.group_ids)
            OR NEW.low_traffic_display IS DISTINCT FROM OLD.low_traffic_display
            OR (COALESCE((NEW.low_traffic_display->>'minimum_real_requests')::bigint, 0) = 0
                AND COALESCE((NEW.low_traffic_display->>'probes_per_round')::integer, 0) > 0
                AND NEW.health_thresholds->'minimum_sample' IS DISTINCT FROM OLD.health_thresholds->'minimum_sample')
        THEN
            NEW.probe_generation := NEW.version;
        ELSE
            NEW.probe_generation := OLD.probe_generation;
        END IF;
    END IF;

    IF NEW.tps_reference_ranges IS DISTINCT FROM previous_ranges THEN
        SELECT entry.key INTO invalid_id
        FROM jsonb_each(NEW.tps_reference_ranges) entry
        WHERE entry.value IS DISTINCT FROM previous_ranges->entry.key
          AND NOT EXISTS (
              SELECT FROM groups g WHERE g.id=entry.key::bigint AND g.deleted_at IS NULL FOR SHARE
          )
        LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'unknown TPS reference group %', invalid_id
                USING ERRCODE='23503', CONSTRAINT='channel_monitor_v2_tps_reference_group';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER channel_monitor_v2_config_before_write BEFORE INSERT OR UPDATE ON channel_monitor_v2_config
FOR EACH ROW EXECUTE FUNCTION channel_monitor_v2_config_before_write();
