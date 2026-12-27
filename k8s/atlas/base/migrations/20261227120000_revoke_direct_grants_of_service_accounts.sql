-- Every process now works through its database role (OpenSpec change
-- grant-each-process-only-what-it-uses), so what the users of service accounts
-- and PUBLIC still hold directly is revoked. A person's user (a name without
-- the .iam suffix) and app_writer keep what they have.

-- Default privileges first, so that nothing created from here on carries them.
DO $$
DECLARE
  d record;
BEGIN
  FOR d IN
    SELECT DISTINCT
      pg_get_userbyid(da.defaclrole) AS creator,
      n.nspname AS schema_name,
      CASE da.defaclobjtype WHEN 'r' THEN 'TABLES' WHEN 'S' THEN 'SEQUENCES' WHEN 'f' THEN 'FUNCTIONS' WHEN 'T' THEN 'TYPES' END AS kind,
      g.rolname AS grantee
    FROM pg_default_acl da
    JOIN pg_namespace n ON n.oid = da.defaclnamespace
    CROSS JOIN LATERAL aclexplode(da.defaclacl) a
    JOIN pg_roles g ON g.oid = a.grantee
    WHERE n.nspname IN ('app', 'dbos', 'musicbrainz') AND g.rolname LIKE '%@%.iam'
  LOOP
    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I REVOKE ALL ON %s FROM %I',
      d.creator, d.schema_name, d.kind, d.grantee);
  END LOOP;
END $$;

-- Revoking a table revokes its column privileges too.
DO $$
DECLARE
  iam_role text;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE '%@%.iam' LOOP
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA app, dbos, musicbrainz FROM %I', iam_role);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA app, dbos, musicbrainz FROM %I', iam_role);
    EXECUTE format('REVOKE ALL ON ALL FUNCTIONS IN SCHEMA app, dbos, musicbrainz FROM %I', iam_role);
    EXECUTE format('REVOKE ALL ON SCHEMA app, dbos, musicbrainz FROM %I', iam_role);
  END LOOP;
END $$;

-- PUBLIC holds EXECUTE on a function unless it is revoked: the functions of the
-- btree_gist and pg_trgm extensions and of the workflow engine. Indexes and
-- constraints use an extension's support functions without the privilege.
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA app, dbos, musicbrainz FROM PUBLIC;
