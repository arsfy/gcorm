DECLARE
    source_row jsonb;
BEGIN
    IF TG_OP = 'DELETE' THEN
        source_row := to_jsonb(OLD);
    ELSE
        source_row := to_jsonb(NEW);
    END IF;
    INSERT INTO {{b}}_inbox.audit(source_table, source_id, op)
    VALUES (TG_TABLE_NAME, (source_row ->> TG_ARGV[0])::bigint, TG_OP);
    RETURN NULL;
END;
