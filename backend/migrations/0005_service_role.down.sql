DROP INDEX IF EXISTS imports_external_id_key;
ALTER TABLE imports DROP COLUMN IF EXISTS result;
ALTER TABLE imports DROP COLUMN IF EXISTS external_id;
ALTER TABLE imports DROP COLUMN IF EXISTS source;

DELETE FROM users WHERE role = 'service';
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check
    CHECK (role IN ('admin','viewer'));
