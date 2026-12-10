-- Migration 243 may have inspected a same-named constraint in another schema.
-- Match the exact relations ALTER TABLE will use, including on already-upgraded databases.
DO $$
DECLARE
    monitor_table regclass;
    check_name text;
    previous_definition text;
BEGIN
    FOREACH monitor_table IN ARRAY ARRAY['channel_monitors'::regclass, 'channel_monitor_request_templates'::regclass]
    LOOP
        SELECT relname || '_provider_check' INTO check_name FROM pg_class WHERE oid = monitor_table;
        SELECT pg_get_constraintdef(oid) INTO previous_definition
          FROM pg_constraint
         WHERE conrelid = monitor_table AND conname = check_name;

        IF previous_definition IS NULL OR strpos(previous_definition, quote_literal('ollama_cloud')) = 0 THEN
            EXECUTE format('ALTER TABLE %s DROP CONSTRAINT IF EXISTS %I', monitor_table, check_name);
            EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (provider IN (
                ''openai'', ''anthropic'', ''gemini'', ''grok'', ''antigravity'', ''kimi'',
                ''zhipu'', ''deepseek'', ''minimax'', ''opencode_go'', ''ollama_cloud''))',
                monitor_table, check_name);
        END IF;
    END LOOP;
END $$;
