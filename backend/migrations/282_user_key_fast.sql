ALTER TABLE groups
    ADD COLUMN allow_user_key_fast boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT groups_user_key_fast_policy CHECK (
        NOT allow_user_key_fast OR (
            platform IN ('openai', 'composite') AND
            NOT (force_openai_fast OR force_openai_ultrafast OR free_openai_fast)
        )
    );
ALTER TABLE api_keys ADD COLUMN user_fast_enabled boolean NOT NULL DEFAULT false;

-- Applies to individual, bulk, administrator and older writers changing bindings.
CREATE FUNCTION clear_fast_on_key_group_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.user_fast_enabled := false;
    RETURN NEW;
END;
$$;
CREATE TRIGGER clear_fast_on_key_group_change BEFORE UPDATE OF group_id ON api_keys
FOR EACH ROW WHEN (OLD.group_id IS DISTINCT FROM NEW.group_id)
EXECUTE FUNCTION clear_fast_on_key_group_change();

-- The group row lock serializes this cleanup with an opt-in's FOR SHARE read.
CREATE FUNCTION clear_fast_on_group_revocation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE api_keys SET user_fast_enabled = false, updated_at = now()
    WHERE group_id = NEW.id AND user_fast_enabled;
    RETURN NEW;
END;
$$;
CREATE TRIGGER clear_fast_on_group_revocation AFTER UPDATE OF allow_user_key_fast ON groups
FOR EACH ROW WHEN (OLD.allow_user_key_fast AND NOT NEW.allow_user_key_fast)
EXECUTE FUNCTION clear_fast_on_group_revocation();
