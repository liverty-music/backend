// Command move-identity-names is the one-time program that moves the names
// typed at sign-up from Zitadel to the User's full name (OpenSpec change
// separate-display-name-from-legal-name, design decision 6). It is deleted
// after its two runs.
//
// An operator runs it from a laptop: DATABASE_URL reaches the database through
// the db-proxy of the cloud-provisioning runbook cloud-sql-access, as the
// operator with the role app_writer (options='-c role=app_writer
// -c search_path=app'), and the Zitadel variables are those of the identity
// service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/cmd/move-identity-names/internal/move"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel/route"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	which := flag.String("run", "", "copy or overwrite")
	dryRun := flag.Bool("dry-run", false, "report what the run would do and change nothing")
	flag.Parse()

	env := map[string]string{}
	for _, name := range []string{"DATABASE_URL", "OIDC_ISSUER_URL", "ZITADEL_MACHINE_KEY_FOR_BACKEND_APP_PATH", "ZITADEL_PRODUCT_ORG_ID"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			return errors.New(name + " is not set")
		}
	}
	r, err := route.New(env["OIDC_ISSUER_URL"], os.Getenv("ZITADEL_INTERNAL_URL"))
	if err != nil {
		return err
	}
	identities, err := zitadel.NewIdentityNames(ctx, r, env["ZITADEL_MACHINE_KEY_FOR_BACKEND_APP_PATH"])
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, env["DATABASE_URL"])
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	return move.Do(ctx, move.Run(*which), *dryRun, env["ZITADEL_PRODUCT_ORG_ID"], identities, conn, os.Stdout)
}
