BEGIN
    -- Dollar delimiters in the body must survive export and deployment.
    PERFORM $msg$don't split ; $$ $gco$ $msg$;
    INSERT INTO {{b}}_aux.import_row(slot, source_key)
    VALUES (p_slot, p_key)
    ON CONFLICT (source_key) DO NOTHING;
END;
