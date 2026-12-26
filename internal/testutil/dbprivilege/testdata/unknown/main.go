// Command unknown is an example process of the tests of dbprivilege: it runs a
// statement whose text only its input names.
package main

import (
	"context"
	"os"

	"github.com/jackc/pgx/v5"
)

func main() {
	run(context.Background(), &pgx.Conn{})
}

func run(ctx context.Context, conn *pgx.Conn) {
	_, _ = conn.Exec(ctx, os.Args[1])
}
