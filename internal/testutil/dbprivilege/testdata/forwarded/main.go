// Command forwarded is an example process of the tests of dbprivilege: it
// reads things through a type that embeds a pgx transaction, whose promoted
// methods pass on the statement of their caller.
package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type releasing struct{ pgx.Tx }

func main() {
	read(context.Background(), releasing{})
}

func read(ctx context.Context, tx pgx.Tx) {
	_ = tx.QueryRow(ctx, `SELECT name FROM things WHERE id = $1`, "").Scan(new(string))
}
