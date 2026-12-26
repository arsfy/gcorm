INSERT INTO {{b}}_inbox.clock(singleton, revision)
VALUES (true, 0)
ON CONFLICT (singleton) DO NOTHING;
