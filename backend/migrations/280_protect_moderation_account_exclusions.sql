-- Older replicas replace the entire JSON setting and omit excluded_account_ids.
-- Reject that replacement atomically while the row contains exclusions.
CREATE OR REPLACE FUNCTION protect_moderation_account_exclusions()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    previous_ids jsonb;
BEGIN
    BEGIN
        previous_ids := OLD.value::jsonb -> 'excluded_account_ids';
    EXCEPTION WHEN invalid_text_representation THEN
        -- Allow repair of an invalid historical value.
        RETURN NEW;
    END;
    IF jsonb_typeof(previous_ids) = 'array' AND previous_ids <> '[]'::jsonb THEN
        IF jsonb_typeof(NEW.value::jsonb -> 'excluded_account_ids') IS DISTINCT FROM 'array' THEN
            RAISE EXCEPTION 'Replacing content_moderation_config requires explicit excluded_account_ids; use an upgraded server'
                USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS protect_moderation_account_exclusions ON settings;
CREATE TRIGGER protect_moderation_account_exclusions
BEFORE UPDATE OF value ON settings
FOR EACH ROW WHEN (OLD.key = 'content_moderation_config' AND OLD.value IS DISTINCT FROM NEW.value)
EXECUTE FUNCTION protect_moderation_account_exclusions();
