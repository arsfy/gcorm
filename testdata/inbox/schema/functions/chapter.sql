BEGIN
    -- Dollar delimiters in the body must survive export and deployment.
    PERFORM $msg$don't split ; $$ $gco$ $msg$;
    INSERT INTO {{b}}_inbox.outbox(bid, chapter_id)
    VALUES (p_bid, p_chapter)
    ON CONFLICT (chapter_id) DO NOTHING;
END;
