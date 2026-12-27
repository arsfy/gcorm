INSERT INTO {{b}}_aux.run_state(singleton, revision)
VALUES (true, 0)
ON CONFLICT (singleton) DO NOTHING;
