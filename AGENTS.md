<poly-repo-context repo="backend">
  <responsibilities>Go API server following Clean Architecture. Connect-RPC services,
  pgx for PostgreSQL, manual factory functions for DI, Atlas for DB migrations.</responsibilities>
  <essential-commands>
    scripts/atlas-dev.sh atlas migrate diff --env local &lt;name&gt;  # Generate DB migration
    atlas migrate apply --env local            # Apply migrations locally
  </essential-commands>
</poly-repo-context>

<agent-rules>

## OpenSpec (planning lives in the store)

This repository carries no planning of its own: `openspec/config.yaml` declares `store: openspec-store` (the `liverty-music/specification` repository), so every `openspec` command run here resolves to that store, as the `Using OpenSpec root: openspec-store` banner confirms. The procedure for a change, local and cloud, is the `specification` README "Development workflow"; what binds a session here:

- **Before implementing**, read the change and the affected specs inside the change's `specification` worktree (see below; `openspec show <change>`, `openspec instructions apply --change <change>`, `openspec show <spec-id> --type spec`) and implement against the spec, not against memory.
- **The store must resolve.** Run `openspec doctor` on a fresh machine and at the start of every cloud thread; when the store is not registered, register a `specification` checkout as the README says ("Local setup", "Cloud").
- **A change lives in its own `specification` worktree** (`specification/.claude/worktrees/<change>`). Run its `openspec` commands there without `--store`, and check off `tasks.md` and update `design.md` there, committed. Run from this repository, `openspec` reads the store checkout on `main`, which does not hold the progress of a change in flight; write nothing there. This overrides the `openspec-*` skills and `/opsx` commands, which tell you to keep `--store` on every command.
- **Every PR cites its change**: the `OpenSpec-Change` (or `OpenSpec-Spec`) field and the store commit in the template's OpenSpec Traceability section.
- **The close-out is not run from this repository.** The change's `specification` session closes it out once every implementing PR has merged and the release is confirmed in production (`specification` README "Lifecycle of a change", step 5). Never run `openspec archive` here: through the store pointer it would rewrite the store checkout instead of the change's branch.
- **Checks before a commit**: in a local session the commit hook runs `make pre-commit` (lint and tests of the changed packages, `scripts/pre-commit.sh`) and the push hook runs `make pre-push` (`make check`); do not run them yourself just before committing or pushing. Cloud threads run no repository hooks: there, run `make check` before committing. CI is the gate.

## Cross-repo workflow (poly-repo)

This repo is one of four under `liverty-music/`: `specification` (proto schema + OpenSpec store), `backend`, `frontend`, `cloud-provisioning`. The full release process lives in the specification repo's AGENTS.md; the rules that bind work here are:

- **Dependency order**: specification PR merge → GitHub Release (`vX.Y.Z`) → BSR remote generation → this repo can build with the new types. Never generate protobuf code locally; consume it from BSR (see the `consume-proto-release` skill).
- **Do not open a PR, even a draft, before BSR gen completes.** CI fails on the missing types and creates review noise. Start the code that needs the new types once the generated package is available. Exception: the user explicitly asks for parallel review; then annotate the PR with "Depends on BSR gen for vX.Y.Z".
- Monitor BSR gen with `gh run list --repo liverty-music/specification --workflow buf-release.yml --limit 3`.

## Entity Tags

Entity types in `internal/entity/` are pure structs without struct tags, with one exception. Wire contracts carry `json` tags in `internal/entity`: the inputs of workflows recorded as JSON (`ConcertDiscoveredData` and the types it embeds, `TicketSaleReminderDueData`, `UserPasskeyChangedData`, `NotificationSubject`) and the Web Push `NotificationPayload`. The tags pin the field names so renaming a Go field cannot silently break a recorded workflow input or the service worker. Do not add tags to other entity types, and do not strip these tags without a wire-compatibility plan.

## Announcements

A fact is announced by the entity behavior that stores it, in the same transaction, through the outbox (`messaging.Outbox`, table `watermill_events_outbox`); the forwarder in `workflow-worker` delivers each row to NATS JetStream. No code publishes to NATS directly, and usecases never announce. Design reference: `docs/event-delivery-design.md` in the `specification` repository.

- A behavior announces only when it changed something (a guard, rows affected, `RETURNING`), so a retried call or a redelivered message announces nothing a second time. A failure to record the announcement fails the behavior with Unavailable and stores nothing.
- A repository announces the changed entity itself; `rdb`'s generic `announce` helpers accept only the types listed in its `announced` constraint (`internal/infrastructure/database/rdb/announce.go`), and the Outbox encodes the entity through the `messaging.Encoder` that `internal/adapter/pb` implements (`AnnouncementEncoder`, wired in `internal/di`). A new announced type goes into both lists and the encoder's table test. A payload the encoder cannot encode fails the behavior with Internal.
- The payload is the changed entity as its `entity/v1` message in binary protobuf (the `ForAnnouncement` variants clear a User's full name, phone number and identity-provider display name and a PushSubscription's push address and keys, which no announcement carries; an email address and the rest of the entity, an Order's payment details included, are carried), or a list message of one entity type; what the announcement is about, when the payload does not say it, is `ce_subject`. Each announcement gets a UUIDv7 id, its `ce_id`, the same on every delivery.
- Every repository method that announces says so in a `# Announces` section of its Go doc: the subject, the payload and when nothing is announced.
- An event is named after its entity in every layer (OpenSpec change `align-event-names-with-entities`, design decision 1). The event `<Entity>.<What>` of the specs (`LotteryEntry.Won`) has the subject `<ENTITY>.<what>` (`LOTTERY_ENTRY.won`, always two tokens) in the stream `<ENTITY>`, the constant `Subject<Entity><What>` in `internal/entity/event_data.go`, and, when the analytics consumer forwards it, the PostHog name of its subject in lower case (`lottery_entry.won`). A new entity's first event also needs its stream in `internal/infrastructure/messaging/streams.go` and its test data, and, in cloud-provisioning, the Stream CR, a Consumer CR per behavior and a KEDA trigger. An event is split by state only where some consumer reacts to the states differently; a behavior of several states lists their subjects in the behavior table and tells the state from the subject (`ce_type`).
- A receiver decodes the protobuf payload, reads values not on the entity by id, and names its own guard against a repeated delivery (a send time, a unique key, a workflow named after the announcement id, PostHog's `uuid`).
- A request for one receiver with no stored change behind it is not an announcement: the requester starts the receiver's workflow through `usecase.Workflows`, named `<workflow name>:<business key>`, so a repeated request starts nothing new. When every call is a new request (an email verification resend, a passkey recovery link), the key is a fresh id per allowed call and the requester's rate limit bounds how often it runs.

## Key Technical Decisions

### Naming Conventions

- **Timestamps**: one name in every layer, the present-tense verb of the moment it records followed by `time`: DB column and proto `sign_time` (`TIMESTAMPTZ`), Go `SignTime` (`time.Time`), log key `sign_time`, never `_at` and never a past participle (`SignedTime`). Only the last word before `time` is the verb; words before it keep their own form (`sold_email_send_time` is the send time of the "sold" email). Where the present tense reads badly, use a verb that reads well and means the same (`find_time`, `sell_time`). `scripts/lint-schema.sh` rejects any `*_at` column.
    - **External names**: a key another system defines (Zitadel's `created_at`, Stripe's `expires_at`) stays on the wire; the Go field that holds it follows the rule (`CreateTime time.Time \`json:"created_at"\``).
    - **Wall-clock times**: a time people announce as a clock time at a place, in the future when stored, is kept as that wall-clock time with its time zone (`TIME` or zone-less `TIMESTAMP` in a `local_*` column, `entity.TimeOfDay` in Go), and the instant is computed by `entity.LocalInstant` or in SQL with `AT TIME ZONE`. A moment that has happened stays `TIMESTAMPTZ`.
    - **When a timestamp exists**: only when an entity field in the spec needs it; no audit metadata (`update_time`, `delete_time` are rejected by `scripts/lint-schema.sh`). When the field means "when the record was created", name it `create_time` / `CreateTime` (AIP-148), not a synonym such as `configure_time` or `record_time`.

### Go conventions

General Go guidance comes from the `go` plugin skills (go-errors, go-doc-comments, go-layout, go-testing, go-postgres, go-connect-rpc). This repository's choices on top of them:

- **Layers**: `internal/entity` (types and the ports they need), `internal/usecase`, `internal/adapter` (RPC handlers, event consumers), `internal/infrastructure` (database, external APIs), wired in `internal/di`. Dependencies point inward; see the review criteria below for the rules a review checks.
- **Errors** crossing a layer are `apperr` errors (`github.com/pannpers/go-apperr`) with a code; the RPC layer maps the code to a Connect code.
- **Doc comments** on interface methods list the apperr codes they return under a `# Possible errors` heading (cf. `internal/entity/identity_verification.go`). The list items are indented (`//   - NotFound: ...`); an unindented `- ` line is not rendered as a list.
- **Tests** live in the external `_test` package, assert with testify (`require` for preconditions, `assert` for the rest), and stub ports with the mockery v3 mocks (`make mocks` regenerates them from `.mockery.yml`). The one exception is the workflow engine: usecase tests run a workflow through the `usecase.Flow` runners in `internal/usecase/inline_flow_test.go` (and the runners built on them), which reproduce what DBOS does with steps, replay, retries and `Recv` timeouts. A runner may only reproduce engine behaviour; anything else a test needs is a mock expectation.
- **IDs** are UUIDv7 strings from `entity.NewID()` (`internal/entity/id.go`).

### Database schema

`schema.sql` (`internal/infrastructure/database/rdb/schema/schema.sql`) is the desired state, and `make lint-schema` (`scripts/lint-schema.sh`) enforces its policies: no `SERIAL`, `TIMESTAMPTZ` only (except a wall-clock `local_*` column), no `update_time` / `delete_time`, no `*_at` column, `TEXT` with a `CHECK` instead of `VARCHAR`, and a `COMMENT ON` for every table and column. Functions are not in `schema.sql`: Atlas Community cannot read them, and one there makes `atlas migrate diff` refuse to run without `atlas login` (#765); a function is written by hand in a migration (`db-migration-workflow` skill). General PostgreSQL guidance comes from the `postgres` plugin skills (postgres-schema, postgres-migration).

## Development Workflows

### Consuming New Proto Types (after BSR gen)

Upgrade procedure: see the `consume-proto-release` skill.

### Database Migrations

Production migrations are handled by the **Atlas Kubernetes Operator** — the backend application does NOT run migrations at startup.

Migration workflow (local generation, operator deployment, kustomization update): see the `db-migration-workflow` skill.

### Durable workflows

A process that must survive a stopped process is a workflow, not a sweeper: a usecase method `func(ctx context.Context, f usecase.Flow, in In) (Out, error)` whose ordered steps run through `f.Step` (or `usecase.Step`), registered by a stable name with `workflow.Register` in the workflow worker (`cmd/worker`). Other workloads only start, signal and await workflows through `usecase.Workflows`. The engine is DBOS Transact (`internal/infrastructure/workflow`); usecases never import it. General DBOS guidance comes from DBOS's official `dbos-golang` skill (`.claude/skills/dbos-golang`, pinned in `skills-lock.json`; update it with `npx skills update dbos-golang`, never by hand), and the rules below are this repository's choices on top of it. A resumed run replays the recorded results of completed steps, so it must take the same path as the first run:

- Read every value that can change between runs (the clock, new ids, random numbers, rows) inside a step, never in the workflow body.
- Keep step names stable; a step is matched by its position and name.
- Change the steps of a registered workflow only under `if patched, err := f.Patched(ctx, "<change>")`. Once no run started before the patch is left, replace that call with `f.DeprecatePatch(ctx, "<change>")`, and remove it in a later change. Never change the application version for it.
- Return a business outcome (a card that can no longer be charged) as the workflow's result. An error ends the workflow and pages an admin (`workflow.needs_admin`).
- Return errors from `Flow` and `Workflows` as they are. A conflict (another execution owns the workflow, `dbos.ErrConflictingWorkflowID`) or a cancellation must reach DBOS, never be swallowed or retried in the usecase.
- A child workflow that must outlive its parent is started with `context.WithoutCancel(ctx)`.
- A step that fails with `Unavailable` or `DeadlineExceeded` is retried up to the workflow's deadline (pass `usecase.WithDeadline` when the work must end by a time); any other error is not retried. An external call's idempotency key names the business operation (`refund:<order>`), not the workflow run.
- A step may run again after its effect happened: the worker was killed, or a redeploy found the step still running after the 20 seconds `Runtime.Close` waits for. Make the effect safe to repeat (a database guard, or a lookup at the provider before creating, since Stripe prunes idempotency keys after 24 hours), and do not derive a later step from what the first call of a behavior returned (`changed`, `escalated`): read the state in a step before it.
- A queue's settings live only in code, where the queue is registered; never change them at runtime, because the next start of the worker overwrites them.

**Upgrading `github.com/dbos-inc/dbos-transact-golang`**: the workloads never migrate the `dbos` schema themselves (`SkipMigrations`), and a worker whose schema is behind refuses to start. Before bumping the module, add an Atlas migration holding the output of `go run github.com/dbos-inc/dbos-transact-golang/cmd/dbos@<new version> migrate --print-migrations <first new number>` between the `-- BEGIN/END dbos migrate --print-migrations <n>` markers (see `20261027120000_create_dbos_schema.sql`), with `-- atlas:txmode none` at the top. `TestDBOSMigrationsMatchModule` fails until the committed SQL matches the module, and names the number to print. These migrations have no counterpart in `schema.sql`; `atlas.hcl` keeps `migrate diff` from dropping the `dbos` schema.

A workflow that needs an admin, and the `workflow` subcommands that resolve it, are in the cloud-provisioning runbook `docs/runbooks/workflow-needs-admin.md`.

### Gemini A/B Evaluation Harness

See `internal/infrastructure/gcp/gemini/AGENTS.md`.

### Local test PostgreSQL (shared by every checkout)

All checkouts and worktrees share one server: the `postgres` container of `compose.yml` (project `liverty-music-backend`, port 15432). Each database test gets a database of its own from `testutil.NewDatabase`, so tests of different checkouts do not collide; the server itself is the shared part.

- `make test` runs `scripts/test-postgres.sh up`: it starts the container when it is not running, never recreates it (another checkout may be running tests on it), and fails when a `-c name=value` setting of `compose.yml` differs from the running server's. Then merge `origin/main` into the checkout; recreate the server (`docker compose up -d --force-recreate postgres --wait`) only when no test is running anywhere. A change to the server's options in `compose.yml` therefore needs that recreation once by whoever merges it.
- `make test-db-clean` drops the `testdb_tpl_*` templates and the kept copies of failed tests that are older than a day and have no session. Run it when no test is running; `DRY_RUN=1` lists what it would drop.
- A checkout that needs a server of its own sets `TEST_DB_PORT` to the port of a throwaway container you run yourself (`testutil.DatabasePort` and the scratch-database tests read it); `make test` then does not touch compose.

### Cloud SQL Access (dev and prod, via port-forward)

For integration tests use the local test PostgreSQL (previous section) instead.

See [docs/dev-db-access.md](docs/dev-db-access.md), which points to the cloud-provisioning runbook (ephemeral `db-proxy` Pod, personal IAM login, read-only).

## Review criteria (flag violations; quote the rule + link the existing code compared against)

- Handlers in `internal/adapter/rpc/` only map Proto↔Entity (via `internal/adapter/pb`) and call a UseCase — no business logic or repo access (cf. `follow_handler.go`).
- Errors crossing a layer carry an apperr code: repos via `toAppErr` (`rdb/errors.go`), external via `api.FromHTTP`. A bare `fmt.Errorf` across a boundary is a violation.
- A new handler MUST be registered in `internal/di/provider.go` in the correct list (admin vs consumer).
- Interfaces are defined where consumed (`internal/entity/`, `internal/usecase/`); impls in `infrastructure/`/`adapter/`.
- Nullable columns scan into `sql.Null*` and are `.Valid`-checked before assignment (cf. `user_repo.go scanUser`).
- Every new column (timestamps included) maps to an entity field the spec defines; a column no spec requirement uses is a violation, and a creation-time column is named `create_time`, not a synonym.
- A write that checks a condition and then acts (a delete refused while a record exists, a create limited by a count) runs the check and the write in one transaction and locks the rows that the paths creating those records also lock (cf. `checkout_repo.go` `checkoutUserLockQuery`). A delete of dependent rows filters by the states the check allowed, so a row created after the check makes a RESTRICT foreign key fail instead of vanishing.
- A transaction that inserts a row referencing a parent that other paths lock (a TicketStock, a User) takes that parent's lock explicitly, in the documented order (user, then stock, then the stock's Orders, Tickets and listings), before it locks anything that comes after the parent in that order. The INSERT's foreign-key check also locks the parent, but only at INSERT time, which may be out of order and forms a deadlock with a path that holds the parent and waits for the later rows (cf. `resale_listing_repo.go` `Create`, which takes `ticketStockLockQuery` right after `lockUserForCreate` and before the Order).
- A database conflict, a deadlock (SQLSTATE 40P01) or a serialization failure (40001), is Unavailable (`rdb/errors.go` `pgErrorCodes`): PostgreSQL has rolled back the whole transaction, and the caller retries it as any other Unavailable failure (a workflow step through its retry policy, the fan app through its interceptor). A repository never retries it in a loop of its own.
- A different filter is a different method (`ListByArtist`), not an optional parameter on an existing one; an optional value is a pointer (cf. `VenueRepository.GetByListedName` `adminArea *string`), never `""` or `0` meaning "absent".
- A setting the app depends on has no default: it is `required:"true"` or in the non-local `requireSet` list of `pkg/config`, so startup outside `ENVIRONMENT=local` stops and names the missing variable. A workload's duties follow `API_WORKLOAD`, never the presence of a credential, and a deployed environment never falls back to a no-op adapter, stub or empty value (backend#572: admin refunds were silently off in prod). Secrets flow ESC → Pulumi → GSM → ESO; never create a GSM secret by hand.
- A usecase test stubs its ports with the mockery mocks in `mocks/`; a hand-written fake does not grow behaviour the real implementation lacks.

</agent-rules>
