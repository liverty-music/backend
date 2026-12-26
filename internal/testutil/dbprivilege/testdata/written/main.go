// Command written is an example process of the tests of dbprivilege: it names
// its statements in the ways the backend does.
package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const byID = ` WHERE id = $1`

var listed = []string{
	`DELETE FROM things WHERE name = $1`,
}

func main() {
	ctx := context.Background()
	conn := &pgx.Conn{}
	rename(ctx, conn, `UPDATE things SET name = $2`+byID)
	for _, q := range listed {
		_, _ = conn.Exec(ctx, q, "")
	}
	for _, st := range []struct{ query, what string }{{`SELECT 1 FROM things` + byID + ` FOR UPDATE`, "lock"}} {
		_, _ = conn.Exec(ctx, st.query, st.what)
	}
	_, _ = conn.CopyFrom(ctx, pgx.Identifier{"app", "notes"}, []string{"id"}, nil)
}

func rename(ctx context.Context, conn *pgx.Conn, query string) {
	_, _ = conn.Exec(ctx, query, "", "")
}
