BEGIN
    -- $gco$ ; $$
    PERFORM 'foo; ''bar''';
    RETURN NEW;
END;
