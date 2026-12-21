package inspect

// The only SQL cnpg-admin sends to PostgreSQL. Each query is one SELECT that
// returns one JSON document, runs in a read-only session (see ConnInfo) and
// takes no input: names are matched in Go, never put into SQL.
//
// Columns that only some PostgreSQL versions have (datlocprovider from 15,
// daticulocale in 15-16, datlocale from 17) are read through to_jsonb(row)
// so one query works on every version CNPG supports.

// serverQuery lists databases and roles. Run it in database "postgres".
const serverQuery = `SELECT json_build_object(
 'version', current_setting('server_version'),
 'inRecovery', pg_is_in_recovery(),
 'maxConnections', current_setting('max_connections')::int,
 'databases', coalesce((SELECT json_agg(json_build_object(
    'name', d.datname,
    'owner', pg_get_userbyid(d.datdba),
    'sizeBytes', CASE WHEN d.datconnlimit <> -2 THEN pg_database_size(d.oid) END,
    'encoding', pg_encoding_to_char(d.encoding),
    'collate', d.datcollate,
    'ctype', d.datctype,
    'localeProvider', to_jsonb(d)->>'datlocprovider',
    'locale', coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale'),
    'connectionLimit', d.datconnlimit,
    'allowConnections', d.datallowconn,
    'isTemplate', d.datistemplate,
    'tablespace', t.spcname,
    'xidAge', age(d.datfrozenxid)) ORDER BY d.datname)
  FROM pg_database d JOIN pg_tablespace t ON t.oid = d.dattablespace), '[]'::json),
 'roles', coalesce((SELECT json_agg(json_build_object(
    'name', r.rolname,
    'superuser', r.rolsuper,
    'inherit', r.rolinherit,
    'createRole', r.rolcreaterole,
    'createDB', r.rolcreatedb,
    'login', r.rolcanlogin,
    'replication', r.rolreplication,
    'bypassRLS', r.rolbypassrls,
    'connectionLimit', r.rolconnlimit,
    'validUntil', r.rolvaliduntil::text,
    'inRoles', coalesce((SELECT json_agg(g.rolname ORDER BY g.rolname)
       FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid
       WHERE m.member = r.oid), '[]'::json)) ORDER BY r.rolname)
  FROM pg_roles r WHERE r.rolname !~ '^pg_'), '[]'::json))`

// activityQuery counts client connections on one instance, grouped by
// database, user, application and state. Run it in database "postgres".
const activityQuery = `SELECT json_build_object(
 'inRecovery', pg_is_in_recovery(),
 'sessions', coalesce((SELECT json_agg(x) FROM (
   SELECT datname AS "database",
     coalesce(usename, '') AS "user",
     coalesce(application_name, '') AS "application",
     coalesce(state, '') AS "state",
     count(*) AS "count",
     count(*) FILTER (WHERE wait_event_type = 'Lock') AS "waitingOnLock",
     coalesce(extract(epoch FROM max(now() - xact_start)), 0)::float8 AS "oldestXactSeconds"
   FROM pg_stat_activity
   WHERE backend_type = 'client backend' AND datname IS NOT NULL AND pid <> pg_backend_pid()
   GROUP BY 1, 2, 3, 4) x), '[]'::json))`

// objectsQuery lists the extensions and schemas of the database it runs in.
const objectsQuery = `SELECT json_build_object(
 'extensions', coalesce((SELECT json_agg(json_build_object(
    'name', e.extname, 'version', e.extversion, 'schema', n.nspname) ORDER BY e.extname)
  FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace), '[]'::json),
 'schemas', coalesce((SELECT json_agg(json_build_object(
    'name', n.nspname, 'owner', pg_get_userbyid(n.nspowner)) ORDER BY n.nspname)
  FROM pg_namespace n
  WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'), '[]'::json))`

// detailQuery is objectsQuery plus the largest tables and the database's
// statistics on the instance it runs on.
const detailQuery = `SELECT json_build_object(
 'extensions', coalesce((SELECT json_agg(json_build_object(
    'name', e.extname, 'version', e.extversion, 'schema', n.nspname) ORDER BY e.extname)
  FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace), '[]'::json),
 'schemas', coalesce((SELECT json_agg(json_build_object(
    'name', n.nspname, 'owner', pg_get_userbyid(n.nspowner)) ORDER BY n.nspname)
  FROM pg_namespace n
  WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'), '[]'::json),
 'tables', coalesce((SELECT json_agg(x) FROM (
   SELECT n.nspname AS "schema", c.relname AS "name",
     pg_total_relation_size(c.oid) AS "totalBytes",
     pg_relation_size(c.oid) AS "tableBytes",
     greatest(c.reltuples, 0)::bigint AS "estimatedRows"
   FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
   WHERE c.relkind IN ('r', 'm', 'p') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
   ORDER BY pg_total_relation_size(c.oid) DESC LIMIT 10) x), '[]'::json),
 'stats', (SELECT json_build_object(
    'commits', s.xact_commit, 'rollbacks', s.xact_rollback,
    'blocksHit', s.blks_hit, 'blocksRead', s.blks_read,
    'deadlocks', s.deadlocks, 'tempBytes', s.temp_bytes,
    'statsReset', s.stats_reset::text)
  FROM pg_stat_database s WHERE s.datname = current_database()))`
