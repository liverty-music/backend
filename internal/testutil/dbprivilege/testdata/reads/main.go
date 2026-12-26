// Command reads is an example process of the tests of dbprivilege: it reads
// things and nothing else.
package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func main() {
	read(context.Background(), &pgx.Conn{})
}

func read(ctx context.Context, conn *pgx.Conn) {
	_ = conn.QueryRow(ctx, `SELECT name FROM things WHERE id = $1`, "").Scan(new(string))
}
