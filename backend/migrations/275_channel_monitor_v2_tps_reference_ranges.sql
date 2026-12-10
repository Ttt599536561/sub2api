ALTER TABLE channel_monitor_v2_config
    ADD COLUMN tps_reference_ranges jsonb NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(tps_reference_ranges) = 'object');
