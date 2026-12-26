package dbprivilege

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// lockAction is the need of a statement that only locks rows. A role that
// updates columns of the table needs nothing more for it; any other is granted
// UPDATE on the key column, the least PostgreSQL accepts.
const lockAction = "LOCK"

// Privilege is one privilege on a schema, a table, a column or a function.
type Privilege struct {
	Action string // SELECT, INSERT, UPDATE, DELETE, EXECUTE, USAGE, ...
	Object string // schema, or schema.name
	Column string // set for a column privilege
}

// String is the privilege as a GRANT names it.
func (p Privilege) String() string {
	action := p.Action
	if action == lockAction {
		action = "UPDATE"
	}
	if p.Column != "" {
		action += " (" + p.Column + ")"
	}
	switch p.Action {
	case "EXECUTE":
		return action + " ON FUNCTION " + p.Object
	case "USAGE":
		return action + " ON SCHEMA " + p.Object
	default:
		return action + " ON " + p.Object
	}
}

// Grants returns the privileges granted to role itself on the objects of
// [Schemas]. What PUBLIC holds is not the role's.
func (p *Planner) Grants(ctx context.Context, role string) ([]Privilege, error) {
	rows, err := p.conn.Query(ctx, `
		WITH r AS (SELECT oid FROM pg_roles WHERE rolname = $1)
		SELECT a.privilege_type, n.nspname || '.' || c.relname, ''
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace, aclexplode(c.relacl) a
		WHERE n.nspname = ANY($2) AND a.grantee = (SELECT oid FROM r)
		UNION ALL
		SELECT a.privilege_type, n.nspname || '.' || c.relname, att.attname
		FROM pg_attribute att JOIN pg_class c ON c.oid = att.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace, aclexplode(att.attacl) a
		WHERE n.nspname = ANY($2) AND a.grantee = (SELECT oid FROM r)
		UNION ALL
		SELECT a.privilege_type, n.nspname || '.' || f.proname, ''
		FROM pg_proc f JOIN pg_namespace n ON n.oid = f.pronamespace, aclexplode(f.proacl) a
		WHERE n.nspname = ANY($2) AND a.grantee = (SELECT oid FROM r)
		UNION ALL
		SELECT a.privilege_type, n.nspname, ''
		FROM pg_namespace n, aclexplode(n.nspacl) a
		WHERE n.nspname = ANY($2) AND a.grantee = (SELECT oid FROM r)`, role, Schemas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []Privilege
	for rows.Next() {
		var g Privilege
		if err := rows.Scan(&g.Action, &g.Object, &g.Column); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// Exemption is a privilege a role holds although the code no longer uses it,
// because a release that still runs does. It is listed with its reason until
// the release that stops using it is out.
type Exemption struct {
	Role      string
	Privilege Privilege
	Reason    string
}

// wanted turns the needs into the grants that meet them: a row lock becomes
// UPDATE on the key column, unless the role updates columns of the table, which
// permit the lock already.
func wanted(needs map[Privilege]string) map[Privilege]string {
	updates := map[string]bool{}
	for need := range needs {
		if need.Action == "UPDATE" {
			updates[need.Object] = true
		}
	}
	grants := map[Privilege]string{}
	for need, by := range needs {
		if need.Action == lockAction {
			if updates[need.Object] {
				continue
			}
			need.Action = "UPDATE"
		}
		grants[need] = by
	}
	return grants
}

// Compare returns one finding for each privilege role needs and lacks, and for
// each it holds and does not need, with the statement that repairs it.
func Compare(role string, needs map[Privilege]string, grants []Privilege, exemptions []Exemption) []string {
	held := map[Privilege]bool{}
	for _, g := range grants {
		held[g] = true
	}
	// used are the grants a need accounts for.
	used := map[Privilege]bool{}
	var findings []string
	for want, by := range wanted(needs) {
		used[want] = true
		if !held[want] {
			findings = append(findings, fmt.Sprintf("%s lacks a privilege %s needs: GRANT %s TO %s;", role, by, want, role))
		}
	}
	exempt := map[Privilege]bool{}
	for _, e := range exemptions {
		if e.Role != role {
			continue
		}
		if !held[e.Privilege] || used[e.Privilege] {
			findings = append(findings, fmt.Sprintf("%s: the exemption for %s is no longer needed, remove it (%s)", role, e.Privilege, e.Reason))
		}
		exempt[e.Privilege] = true
	}
	for _, g := range grants {
		if !used[g] && !exempt[g] {
			findings = append(findings, fmt.Sprintf("%s holds a privilege its code does not use: REVOKE %s FROM %s;", role, g, role))
		}
	}
	slices.SortFunc(findings, strings.Compare)
	return findings
}
