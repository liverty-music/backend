package dbprivilege

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Schemas are the schemas whose privileges are compared.
var Schemas = []string{"app", "dbos", "musicbrainz"}

// The privileges a plan names, by the bits of PostgreSQL's AclMode.
const (
	aclInsert = 1 << 0
	aclSelect = 1 << 1
	aclUpdate = 1 << 2
	aclDelete = 1 << 3
	// firstLowInvalidAttributeNumber offsets the column numbers of a plan.
	firstLowInvalidAttributeNumber = -7
)

var (
	permissionInfo = regexp.MustCompile(`\{RTEPERMISSIONINFO :relid (\d+) :inh \w+ :requiredPerms (\d+) :checkAsUser (\d+) :selectedCols \(b([^)]*)\) :insertedCols \(b([^)]*)\) :updatedCols \(b([^)]*)\)`)
	functionCall   = regexp.MustCompile(`:(?:funcid|opfuncid|aggfnoid|winfnoid) (\d+)`)
	// sessionStatement is a statement that needs no privilege.
	sessionStatement = regexp.MustCompile(`(?i)^\s*(SET|RESET)\s`)
)

// Planner has PostgreSQL plan statements and reads from each plan the
// privileges it will check. It needs a superuser connection to a migrated
// database, with search_path app.
type Planner struct {
	conn      *pgx.Conn
	plans     []string
	relations map[uint32]relation
	functions map[uint32]string
}

type relation struct {
	name    string // schema.name
	columns map[int]string
	key     string // the first column of the primary key
}

// NewPlanner connects to the database of url.
func NewPlanner(ctx context.Context, url string) (*Planner, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	p := &Planner{}
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if strings.HasPrefix(notice.Message, "plan:") {
			p.plans = append(p.plans, notice.Detail)
		}
	}
	if p.conn, err = pgx.ConnectConfig(ctx, config); err != nil {
		return nil, err
	}
	if _, err := p.conn.Exec(ctx, "SET debug_print_plan = on; SET debug_pretty_print = off; SET client_min_messages = log"); err != nil {
		return nil, err
	}
	if err := p.readCatalog(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// Close closes the connection.
func (p *Planner) Close(ctx context.Context) error { return p.conn.Close(ctx) }

func (p *Planner) readCatalog(ctx context.Context) error {
	p.relations = map[uint32]relation{}
	p.functions = map[uint32]string{}
	rows, err := p.conn.Query(ctx, `
		SELECT c.oid, n.nspname || '.' || c.relname, a.attnum, a.attname,
		       COALESCE(a.attnum = i.indkey[0], false)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_index i ON i.indrelid = c.oid AND i.indisprimary
		WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'v', 'm')`, Schemas)
	if err != nil {
		return err
	}
	var (
		oid          uint32
		name, column string
		number       int
		isKey        bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&oid, &name, &number, &column, &isKey}, func() error {
		r, ok := p.relations[oid]
		if !ok {
			r = relation{name: name, columns: map[int]string{}}
		}
		r.columns[number] = column
		if isKey {
			r.key = column
		}
		p.relations[oid] = r
		return nil
	}); err != nil {
		return err
	}
	rows, err = p.conn.Query(ctx, `
		SELECT p.oid, n.nspname || '.' || p.proname
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = ANY($1)`, Schemas)
	if err != nil {
		return err
	}
	_, err = pgx.ForEachRow(rows, []any{&oid, &name}, func() error {
		p.functions[oid] = name
		return nil
	})
	return err
}

// needSet are the privileges needed, each with the first function that needs
// it.
type needSet map[Privilege]string

// add records privilege, and the USAGE of the schema of its object.
func (n needSet) add(privilege Privilege, by string) {
	if _, ok := n[privilege]; !ok {
		n[privilege] = by
	}
	if schema, _, ok := strings.Cut(privilege.Object, "."); ok {
		usage := Privilege{Action: "USAGE", Object: schema}
		if _, ok := n[usage]; !ok {
			n[usage] = by
		}
	}
}

// Needs returns the privileges reach needs, each with the function that needs
// it, and the statements PostgreSQL cannot plan.
func (p *Planner) Needs(ctx context.Context, reach Reach) (map[Privilege]string, []string) {
	needs := needSet{}
	var failed []string
	for _, c := range reach.Copies {
		var oid uint32
		if err := p.conn.QueryRow(ctx, "SELECT $1::regclass::oid", c.Table).Scan(&oid); err != nil {
			failed = append(failed, fmt.Sprintf("%s: COPY %s: %v", c.Func, c.Table, err))
			continue
		}
		needs.add(Privilege{Action: "INSERT", Object: p.relations[oid].name}, c.Func)
	}
	for _, s := range reach.Statements {
		if sessionStatement.MatchString(s.SQL) {
			continue
		}
		plan, err := p.plan(ctx, s.SQL)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v: %s", s.Func, err, oneLine(s.SQL)))
			continue
		}
		p.readPlan(plan, s.Func, needs)
	}
	slices.Sort(failed)
	return needs, failed
}

// plan returns the plan PostgreSQL logs for sql.
func (p *Planner) plan(ctx context.Context, sql string) (string, error) {
	p.plans = nil
	// The simple protocol, so that a statement with parameters is explained
	// without their values.
	if _, err := p.conn.PgConn().Exec(ctx, "EXPLAIN (GENERIC_PLAN) "+sql).ReadAll(); err != nil {
		return "", err
	}
	// PostgreSQL wraps the lines of a plan.
	return strings.Join(strings.Fields(strings.Join(p.plans, " ")), " "), nil
}

// readPlan adds to needs what PostgreSQL checks when the function by runs
// plan.
func (p *Planner) readPlan(plan, by string, needs needSet) {
	for _, m := range permissionInfo.FindAllStringSubmatch(plan, -1) {
		if r, ok := p.relations[parseOID(m[1])]; ok {
			perms, _ := strconv.Atoi(m[2])
			r.addNeeds(perms, strings.Fields(m[6]), by, needs)
		}
	}
	for _, m := range functionCall.FindAllStringSubmatch(plan, -1) {
		if name, ok := p.functions[parseOID(m[1])]; ok {
			needs.add(Privilege{Action: "EXECUTE", Object: name}, by)
		}
	}
}

// addNeeds adds the privileges perms on the relation, the updated columns given
// as a plan numbers them.
func (r relation) addNeeds(perms int, updated []string, by string, needs needSet) {
	for bit, action := range map[int]string{aclSelect: "SELECT", aclInsert: "INSERT", aclDelete: "DELETE"} {
		if perms&bit != 0 {
			needs.add(Privilege{Action: action, Object: r.name}, by)
		}
	}
	if perms&aclUpdate == 0 {
		return
	}
	if len(updated) == 0 {
		// A row lock: UPDATE of any one column is enough.
		needs.add(Privilege{Action: lockAction, Object: r.name, Column: r.key}, by)
	}
	for _, c := range updated {
		n, _ := strconv.Atoi(c)
		needs.add(Privilege{Action: "UPDATE", Object: r.name, Column: r.columns[n+firstLowInvalidAttributeNumber]}, by)
	}
}

func parseOID(s string) uint32 {
	n, _ := strconv.ParseUint(s, 10, 32)
	return uint32(n)
}

func oneLine(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

// Tables returns the tables and views of schema.
func (p *Planner) Tables(schema string) []string {
	var tables []string
	for _, r := range p.relations {
		if strings.HasPrefix(r.name, schema+".") {
			tables = append(tables, r.name)
		}
	}
	slices.Sort(tables)
	return tables
}

// Unintended returns one finding for each privilege of [Schemas] that no
// process may have, whatever its code uses: any privilege of PUBLIC, any
// default privilege of PUBLIC, a process role or a service account's user, and
// any privilege granted directly to a service account's user. processRoles are
// the database roles of the processes.
func (p *Planner) Unintended(ctx context.Context, processRoles []string) ([]string, error) {
	rows, err := p.conn.Query(ctx, `
		WITH acls AS (
			SELECT n.nspname AS schema, format('relation %s.%s', n.nspname, c.relname) AS object, c.relacl AS acl
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			UNION ALL
			SELECT n.nspname, format('column %s.%s.%s', n.nspname, c.relname, a.attname), a.attacl
			FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			UNION ALL
			-- A function without an ACL has the built-in one, EXECUTE for PUBLIC.
			SELECT n.nspname, format('function %s.%s(%s)', n.nspname, f.proname, pg_get_function_identity_arguments(f.oid)), coalesce(f.proacl, acldefault('f', f.proowner))
			FROM pg_proc f JOIN pg_namespace n ON n.oid = f.pronamespace
			UNION ALL
			SELECT n.nspname, format('schema %s', n.nspname), n.nspacl FROM pg_namespace n
		), grants AS (
			SELECT object, a.grantee, a.privilege_type, false AS is_default
			FROM acls, aclexplode(acl) a WHERE schema = ANY($1)
			UNION ALL
			SELECT format('%s in schema %s', d.defaclobjtype, coalesce(n.nspname, '(all)')), a.grantee, a.privilege_type, true
			FROM pg_default_acl d LEFT JOIN pg_namespace n ON n.oid = d.defaclnamespace, aclexplode(d.defaclacl) a
			WHERE (n.nspname = ANY($1) OR d.defaclnamespace = 0) AND a.grantee <> d.defaclrole
		)
		SELECT DISTINCT format('%s holds %s%s on %s', coalesce(r.rolname, 'PUBLIC'), CASE WHEN g.is_default THEN 'the default privilege ' ELSE '' END, g.privilege_type, g.object)
		FROM grants g LEFT JOIN pg_roles r ON r.oid = g.grantee
		WHERE g.grantee = 0 OR r.rolname LIKE '%@%.iam' OR (g.is_default AND r.rolname = ANY($2))`, Schemas, processRoles)
	if err != nil {
		return nil, err
	}
	findings, err := pgx.CollectRows(rows, pgx.RowTo[string])
	// Sorted here, so that the order does not depend on the server's collation.
	slices.Sort(findings)
	return findings, err
}
