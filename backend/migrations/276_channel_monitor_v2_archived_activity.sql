-- A natural retention pass keeps only the first real request per group and UTC
-- hour. All supported activity windows start at an hour boundary.
CREATE TABLE channel_monitor_v2_archived_activity (
    group_id bigint NOT NULL,
    bucket_start timestamptz NOT NULL,
    first_request_at timestamptz NOT NULL,
    PRIMARY KEY (group_id, bucket_start)
);
CREATE INDEX channel_monitor_v2_archived_activity_expiry ON channel_monitor_v2_archived_activity(bucket_start);
