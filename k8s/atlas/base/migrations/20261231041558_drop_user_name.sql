SET LOCAL lock_timeout = '5s';
-- No release writes users.name (OpenSpec change
-- separate-display-name-from-legal-name, design decision 4). Stop rather than
-- lose a value that appeared all the same; the lock keeps one from appearing
-- between the check and the drop.
DO $$
BEGIN
  LOCK TABLE users IN ACCESS EXCLUSIVE MODE;
  IF EXISTS (SELECT 1 FROM users WHERE name <> '') THEN
    RAISE EXCEPTION 'users.name holds a value: move it before the column is dropped';
  END IF;
END $$;
-- Modify "users" table
ALTER TABLE "users" DROP COLUMN "name";
