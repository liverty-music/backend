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

Every change and spec of this repository lives in `liverty-music/specification`, the OpenSpec store `openspec-store` that `openspec/config.yaml` points to. The procedure for a change, local and cloud, is that repository's README "Development workflow". What binds a session here:

- **Before implementing**, read the change and the affected specs (`openspec instructions apply --change <change>`, `openspec show <spec-id> --type spec`) and implement against them.
- **Run a change's `openspec` commands in your code worktree of the change** (or in `specification/.claude/worktrees/<change>`, which it is bound to), and commit `tasks.md` and `design.md` in that `specification` worktree. This repository's main checkout is bound to the `specification` main checkout, which does not hold the progress of a change in flight; write nothing there. `--store openspec-store`, which the generated skills tell you to add, uses the bound checkout too, so it makes no difference here. The `Using OpenSpec root` banner names the checkout a command used.
- **The store checkout must be bound.** `openspec/config.yaml` asks for a dedicated store checkout, and `openspec store bind <specification-checkout>` records which one a checkout or worktree uses. `add-worktree.sh` of the `change-workflow` skill binds a new worktree. Run `openspec doctor` on a fresh machine and at the start of every cloud thread; when nothing is bound, bind it as the README says ("Local setup", "Cloud") instead of cloning the store into this repository, as the CLI's hint suggests.
- **Every PR fills the template's OpenSpec Traceability section**: its change (`OpenSpec-Change`) and the store commit. Only new or different behavior needs a change. A fix that makes the code do what its living spec says, and work that keeps behavior (CI, tooling, documents, refactoring), cites `none` there; a fix names the spec in `OpenSpec-Spec` and carries a test that fails without it. When the living spec itself is silent or wrong, correct it in a `specification` PR of its own, without a change.
- **Never run `openspec archive` here.** The change's parent session, the one that planned it, closes it out (README "Lifecycle of a change", step 5).
- **`.agents/skills/openspec*` is generated** by the OpenSpec CLI, at the version `specification` pins; do not edit it (README "Upgrading OpenSpec").
- **Checks before a commit**: in a local session the commit hook runs `make pre-commit` (lint and tests of the changed packages) and the push hook runs `make pre-push` (`make check`); do not run them yourself just before. Cloud threads run no hooks: run `make check` before committing. CI is the gate.

## Cross-repo workflow (poly-repo)

A proto change reaches this repository through a specification Release and BSR (order: the specification repo's AGENTS.md; upgrade: the `consume-proto-release` skill). Never generate protobuf code locally.

**Do not open a PR, even a draft, before BSR gen completes** (`gh run list --repo liverty-music/specification --workflow buf-release.yml --limit 3`): CI fails on the missing types. Exception: the user explicitly asks for parallel review; then annotate the PR with "Depends on BSR gen for vX.Y.Z".

## Entity Tags

Entity types in `internal/entity/` are pure structs without struct tags, with one exception. Wire contracts carry `json` tags in `internal/entity`: the inputs of workflows recorded as JSON (`ConcertDiscoveredData` and the types it embeds, `TicketSaleReminderDueData`, `UserPasskeyChangedData`, `NotificationSubject`) and the Web Push `NotificationPayload`. The tags pin the field names so renaming a Go field cannot silently break a recorded workflow input or the service worker. Do not add tags to other entity types, and do not strip these tags without a wire-compatibility plan.

## Announcements

A fact is announced by the entity behavior that stores it, in the same transaction, through `messaging.Announcer`. The Announcer calls the SQL function `app.record_announcements`, which records one `deliver-announcement` workflow for each announcement; the workflow worker then starts one workflow `receive:<name>` for each receiver of the event. The function is the only way to announce: to announce, a role needs `EXECUTE` on it and no right on the schema `dbos`. Usecases never announce. Design reference: `docs/event-delivery-design.md` in the `specification` repository.

- A behavior announces only when it changed something (a guard, rows affected, `RETURNING`), so a retried call or a repeated step announces nothing a second time. A failure to record the announcement fails the behavior with Unavailable and stores nothing.
- A repository announces the changed entity itself; `rdb`'s generic `announce` helpers accept only the types listed in its `announced` constraint (`internal/infrastructure/database/rdb/announce.go`), and the Announcer encodes the entity through the `messaging.Encoder` that `internal/adapter/pb` implements (`AnnouncementEncoder`, wired in `internal/di`). A new announced type goes into both lists and the encoder's table test. A payload the encoder cannot encode fails the behavior with Internal.
- The payload is the changed entity as its `entity/v1` message in binary protobuf (the `ForAnnouncement` variants clear a User's full name, phone number and display name and a PushSubscription's push address and keys, which no announcement carries; an email address and the rest of the entity, an Order's payment details included, are carried), or a list message of one entity type; what the announcement is about, when the payload does not say it, is `Announcement.About`. Each announcement gets a UUIDv7 id, the same for every receiver and every try.
- Every repository method that announces says so in a `# Announces` section of its Go doc: the subject, the payload and when nothing is announced.
- An event is named after its entity in every layer (OpenSpec change `align-event-names-with-entities`, design decision 1). The event `<Entity>.<What>` of the specs (`LotteryEntry.Won`) has the subject `<ENTITY>.<what>` (`LOTTERY_ENTRY.won`, always two tokens), the constant `Subject<Entity><What>` in `internal/entity/event_data.go`, and, when a `track-*` receiver forwards it, the PostHog name of its subject in lower case (`lottery_entry.won`). An event is split by state only where some receiver reacts to the states differently; a receiver of several states lists their subjects in its row and tells the state from `Announcement.Subject`.
- A receiver is a row of `receiverHandlers.receivers` (`internal/di/receivers.go`): its name, its subjects, its queue and what it runs. The comment there says how to add and remove one. `TestReceivers_CoverEveryEvent` fails for an event without a receiver.
    - `usecase.ReceiveInStep` for one effect outside the database, `usecase.ReceiveInTransaction` for writes of the database only, and a workflow method of its own for more: a call to another service and the write of its answer are separate steps, so a worker that stops between them does not ask twice.
    - Its queue is the one of the service it calls. A service with a limit of its own gets a queue of its own (`RegisterRateLimitedQueue`).
    - It is tried again for 7 days while it fails with Unavailable or DeadlineExceeded, then an admin is told; any other error tells an admin at once. A shorter `Timeout` is for work a person waits for.
- A receiver decodes the protobuf payload, reads values not on the entity by id, and names its own guard against a repeated delivery (a send time, a unique key, a workflow named after the announcement id, PostHog's `uuid`): a worker that stops after the effect and before the record of the step runs it again.
- A request for one receiver with no stored change behind it is not an announcement: the requester starts the receiver's workflow through `usecase.Workflows`, named `<workflow name>:<business key>`, so a repeated request starts nothing new. When every call is a new request (a passkey recovery link), the key is a fresh id per allowed call and the requester's rate limit bounds how often it runs.

## Key Technical Decisions

### Naming Conventions

- **Timestamps**: one name in every layer, the present-tense verb of the moment it records followed by `time`: DB column and proto `sign_time` (`TIMESTAMPTZ`), Go `SignTime` (`time.Time`), log key `sign_time`, never `_at` and never a past participle (`SignedTime`). Only the last word before `time` is the verb; words before it keep their own form (`sold_email_send_time` is the send time of the "sold" email). Where the present tense reads badly, use a verb that reads well and means the same (`find_time`, `sell_time`). `scripts/lint-schema.sh` rejects any `*_at` column.
    - **External names**: a key another system defines (Zitadel's `created_at`, Stripe's `expires_at`) stays on the wire; the Go field that holds it follows the rule (`CreateTime time.Time \`json:"created_at"\``).
    - **Wall-clock times**: a time people announce as a clock time at a place, in the future when stored, is kept as that wall-clock time with its time zone (`TIME` or zone-less `TIMESTAMP` in a `local_*` column, `entity.TimeOfDay` in Go), and the instant is computed by `entity.LocalInstant` or in SQL with `AT TIME ZONE`. A moment that has happened stays `TIMESTAMPTZ`.
    - **When a timestamp exists**: only when an entity field in the spec needs it; no audit metadata (`update_time`, `delete_time` are rejected by `scripts/lint-schema.sh`). When the field means "when the record was created", name it `create_time` / `CreateTime` (AIP-148), not a synonym such as `configure_time` or `record_time`.

### Go conventions

General Go guidance comes from the `go` plugin skills (go-errors, go-doc-comments, go-testing, go-postgres, go-connect-rpc). This repository's choices on top of them:

- **Layers**: `internal/entity` (types and the ports they need), `internal/usecase`, `internal/adapter` (RPC handlers, event receivers), `internal/infrastructure` (database, external APIs), wired in `internal/di`. Dependencies point inward; see the review criteria below for the rules a review checks.
- **Errors** crossing a layer are `apperr` errors (`github.com/pannpers/go-apperr`) with a code; the RPC layer maps the code to a Connect code.
- **Doc comments** on interface methods list the apperr codes they return under a `# Possible errors` heading (cf. `internal/entity/identity_verification.go`). The list items are indented (`//   - NotFound: ...`); an unindented `- ` line is not rendered as a list.
- **Tests** live in the external `_test` package, assert with testify (`require` for preconditions, `assert` for the rest), and stub ports with the mockery v3 mocks (`make mocks` regenerates them from `.mockery.yml`). The one exception is the workflow engine: usecase tests run a workflow through the `usecase.Flow` runners in `internal/usecase/inline_flow_test.go` (and the runners built on them), which reproduce what DBOS does with steps, replay, retries and `Recv` timeouts. A runner may only reproduce engine behaviour; anything else a test needs is a mock expectation.
- **Tests of `internal/infrastructure/workflow` run in parallel** (`t.Parallel`): each has a database and runtimes of its own, and most of its time is spent waiting on timers and queue reads, so run one by one they push the commit gate past its time limit. A test that replaces process-global state (an OpenTelemetry provider or propagator) does not call it. A setting a test shortens belongs to its `Runtime` (`ShortenStepRetries`, `ShortenDrain`), never to a package variable.
- **Only the test's goroutine ends a test**: `require`, and any helper that calls it, runs there and nowhere else. In another goroutine a failure does not stop the test, and one that comes after the test has ended panics the whole package and hides the first failure. A goroutine sends its error on a channel (cf. `startMigration` in `migrationtest`) or uses `assert` and is waited for; what it needs is seeded before it starts. The condition of `require.Eventually` and `assert.Never` runs in a goroutine too: when it calls such a helper, poll with `testutil.Eventually` and `testutil.Never`.
- **A time limit in a test never covers `testutil.LockMigrations`**, which waits as long as other tests of the shared server hold the lock: take the lock first, then start what is timed.
- **A use case that answers with a workflow's result gets `patientworkflows.New(client)`** in a test that runs a real workflow engine. In production such a call waits 8 seconds (`callerWait`) and then answers Unavailable while the workflow goes on; on a busy machine the test would report that answer as a defect.
- **IDs** are UUIDv7 strings from `entity.NewID()` (`internal/entity/id.go`).

### Database schema

`schema.sql` (`internal/infrastructure/database/rdb/schema/schema.sql`) is the desired state; its policies are in `scripts/lint-schema.sh` (`make lint-schema`). Functions are not in `schema.sql`: Atlas Community cannot read them, and one there makes `atlas migrate diff` refuse to run without `atlas login` (#765); a function is written by hand in a migration (`db-migration-workflow` skill). General PostgreSQL guidance comes from the `postgres` plugin skills (postgres-schema, postgres-migration).

## Development Workflows

### Database Migrations

Production migrations are handled by the **Atlas Kubernetes Operator** — the backend application does NOT run migrations at startup.

Migration workflow (local generation, operator deployment, kustomization update): see the `db-migration-workflow` skill.

### One Event row per concert

One `events` row holds one performance for its whole life: the catalog columns fans read (`series_id` is NULL while only its Organizer knows the Event) and, while an Organizer prepares it, the EventDraft columns (`draft_series_id` and the other `draft_*` columns, `event_draft_artists`). Publishing and merging keep the row, so what hangs on it (TicketStocks, Scanners, TicketJourneys) stays.

- The database keeps one row per performance: the exclusion constraint `ex_events_identity` (venue, date, and every start time of the event: the one fans see and the EventDraft's; an event with neither overlaps every start time of its day; CANCELLED events count). Test data therefore never puts a second event at one Venue and date beside one without a start time, or at a time another event there has.
- A read or write of an Organizer's Events selects by `draft_series_id` as well as `series_id` (`COALESCE(e.draft_series_id, e.series_id)`); `series_id` alone misses the Events being prepared.
- A fan read selects by `series_id` and `publish_state` only and never reads a `draft_*` column.
- A change that discards several EventDrafts calls `discardDrafts` (`rdb/series_events_repo.go`), which discards the Events only their Organizer knows first; a discovered Event judged beside one of those takes its draft start time and shows it to fans.

### Database roles

Each backend process signs in as a database user of its own and holds only what its role grants: the tables and columns its code uses, and the functions it calls. A new use of a table, a new table and a newly started workflow each need a grant in a migration (`db-migration-workflow` skill); `internal/testutil/dbprivilege` fails with the statement to add. An API process serves only the listeners of its `API_WORKLOAD` (`listenersOf` in `internal/di/app.go`).

### Limits of a connection

`rdb.New` limits every connection of every process, so that a process that is stuck or gone does not block the others (spec `components/infrastructure/backend/process/database-waits`):

| Setting | Value | Set for |
|---|---|---|
| `idle_in_transaction_session_timeout` | 60 s | every process (`poolConfigOf`) |
| `client_connection_check_interval` | 5 s | every process (`poolConfigOf`) |
| `lock_timeout` | 5 s | the API servers and the webhook server (`apiPoolOptions` in `internal/di`) |

- The workflow worker and the jobs have no `lock_timeout`: DBOS does not try again to record a workflow's result after it, and the workflow would stay pending. Do not give them one, nor a `statement_timeout`.
- A repository sets no `lock_timeout` of its own. A new limit is a setting of the connection, not of a query.
- A migration sets its own `lock_timeout` as its first statement (`db-migration-workflow` skill).
- A transaction never waits on anything but the database for longer than 60 seconds. Work in memory over many rows runs before the transaction begins (cf. `CatalogArtistRepository.Sync`).

### A change that depends on what it read

Two rules decide where a check and the write that depends on it run (OpenSpec change `close-check-write-gaps`):

1. **No other service is written to**: a `Lock...` method of `usecase.Transactor` (`LockSeries`, `LockUser`, ...) locks one record and runs `fn` in one transaction; every repository call `fn` makes with its ctx joins it. Whatever another service has to answer (a venue lookup, the music catalog) is asked before the lock, and `fn` reads and checks again, because a value read before the lock is stale. Log that something was stored after the method returned. There is one method for each kind of record, never one that takes the kind: a process is granted the locks of the methods its code calls.
2. **Another service is written to** (a charge, a refund, a release): a workflow, with the call and the transaction in separate steps (next section). Stripe is called under the User lock all the same in two cases: `FollowPlanUseCase.Subscribe` starts the subscription there, because its answer is a payment secret that no step may record, and `Subscribe` and `UserUseCase.RunApplyEmailChange` give the Stripe Customer the User's email (`SetCustomerEmail`) there, so that an address read before a change is never written after it. Such a call ends after 30 seconds, by the limit of an API call or a deadline of its own (`setCustomerEmail`).

| Lock | Taken by every change of |
|---|---|
| `LockSeries` | a Series, its Events, TicketSales, TicketStocks and Scanners |
| `LockUser` | a User, its IdentityVerifications, Follows and FollowPlan |
| `LockOrganizer` | an Organizer's status, settings and Artists |
| `LockArtist` | an Artist's OfficialSite |
| `LockConcertCandidate` | a ConcertCandidate |

**Lock order**, for these and for the locks a repository takes itself: Series, User, TicketStock, the stock's Checkouts, entries, Orders, Tickets and listings, then the Event. A transaction that locks an event and then inserts a row of its Series takes the Series first (`FOR KEY SHARE`, cf. `keepSeries`). Where that order cannot be kept, the write carries its condition instead (cf. `ArtistRepository.VerifyMBID`).

### Durable workflows

A process that must survive a stopped process is a workflow, not a sweeper: a usecase method `func(ctx context.Context, f usecase.Flow, in In) (Out, error)` whose ordered steps run through `f.Step` (or `usecase.Step`), registered by a stable name with `workflow.Register` in the workflow worker (`cmd/worker`). Other workloads only start and await workflows through `usecase.Workflows`, whose implementation for them (`workflow.ProcessClient`) calls the database function of the workflow: their database roles reach no table of the engine. A workflow they start therefore needs `app.start_<workflow>` and its grants in a migration (`db-migration-workflow` skill), and a constant name where it is started. The engine is DBOS Transact (`internal/infrastructure/workflow`); usecases never import it. General DBOS guidance comes from DBOS's official `dbos-golang` skill (`.claude/skills/dbos-golang`, pinned in `skills-lock.json`; update it with `npx skills update dbos-golang`, never by hand), and the rules below are this repository's choices on top of it. A resumed run replays the recorded results of completed steps, so it must take the same path as the first run:

- Read every value that can change between runs (the clock, new ids, random numbers, rows) inside a step, never in the workflow body.
- Keep step names stable; a step is matched by its position and name.
- Change the steps of a registered workflow only under `if patched, err := f.Patched(ctx, "<change>")`. Once no run started before the patch is left, replace that call with `f.DeprecatePatch(ctx, "<change>")`, and remove it in a later change. Never change the application version for it. Before you roll back a release that adds or deprecates a patch, check with `/worker workflow list -status PENDING,ENQUEUED,DELAYED,ERROR,CANCELLED,MAX_RECOVERY_ATTEMPTS_EXCEEDED` that no run the newer version started is unfinished or waits for an admin: the older version cannot replay it, neither at startup nor after a `resume` or `fork`.
- Return a business outcome (a card that can no longer be charged) as the workflow's result. An error ends the workflow and pages an admin (`workflow.needs_admin`).
- Return errors from `Flow` and `Workflows` as they are. A conflict (another execution owns the workflow, `dbos.ErrConflictingWorkflowID`) or a cancellation must reach DBOS, never be swallowed or retried in the usecase.
- A child workflow that must outlive its parent is started with `context.WithoutCancel(ctx)`.
- A step that fails with `Unavailable` or `DeadlineExceeded` is retried up to the workflow's deadline (pass `usecase.WithDeadline` when the work must end by a time); any other error is not retried. An external call's idempotency key names the business operation (`refund:<order>`), not the workflow run.
- Each ERROR entry of the worker alerts an admin, so code that runs in a step logs a failure that is tried again (`Unavailable`, `DeadlineExceeded`) at WARNING at most, and returns it (cf. `api.LogFailure`). A step whose last try fails is reported as `workflow needs an admin`. The one exception is a condition a spec says an admin is told about while the step is still tried again (`structured-logging`): it is logged at ERROR in a line of its own for every failed try, with a fixed message an alert filters on (`usecase.LogKeyResaleWinUnresolved`). DBOS's own entries about a retry or a cancelled call are lowered in `internal/infrastructure/workflow/engine_log.go`.
- A step may run again after its effect happened: the worker was killed, or a redeploy found the step still running after the 20 seconds `Runtime.Close` waits for. Make the effect safe to repeat (a database guard, or a lookup at the provider before creating, since Stripe prunes idempotency keys after 24 hours), and do not derive a later step from what the first call of a behavior returned (`changed`, `escalated`): read the state in a step before it.
- Pass the step's context to every call a step makes. A call detached from it (`context.WithoutCancel`) goes on after a stop cancelled the step and holds up the shutdown for as long as the call may take (a concert search: 15 minutes); detach only a call that must finish once begun, with a limit of seconds.
- Workflows that must not overlap for one subject (the changes and Syncs of one subscription, the settles of one Order's Disputes) start with `usecase.InOrderOf(<subject id>)`, on the queue `in-order`. A subject whose workflows also need a start limit of their own has a queue of its own that runs in order (`usecase.InOrderOn`, listed in `usecase.RunsInOrder`): the paid ticket sale searches of one Artist, on `ticket-sale-search`, so that the second finds the first one's search recorded. A start on such a queue without a key is refused, because DBOS would leave the run `ENQUEUED` forever. A run an admin resumes or forks keeps its queue and key.
- A queue whose workflows retry an external service limits the starts in a second (`RegisterWaitedQueue`, `RegisterRateLimitedQueue`), not the runs under way: a run that waits up to an hour for its next try would keep its place and stop the others.
- `RegisterWaitedQueue` reads its queue every 0.2 seconds and is only for workflows a person waits for. Each read is a transaction, also when the queue is empty, and in v1.194.0 two such queues that nobody waited for doubled the rolled-back transactions of the production database. Any other queue is read once a second (`RegisterRateLimitedQueue`).
- An RPC that waits for a workflow waits `callerWait` (8 seconds, below the apps' 10) through `awaitForCaller`, then fails with Unavailable while the workflow goes on.
- A queue's settings live only in code, where the queue is registered; never change them at runtime, because the next start of the worker overwrites them.

**Upgrading `github.com/dbos-inc/dbos-transact-golang`**: the workloads never migrate the `dbos` schema themselves (`SkipMigrations`), and a worker whose schema is behind refuses to start. Before bumping the module, add an Atlas migration holding the output of `go run github.com/dbos-inc/dbos-transact-golang/cmd/dbos@<new version> migrate --print-migrations <first new number>` between the `-- BEGIN/END dbos migrate --print-migrations <n>` markers (see `20261027120000_create_dbos_schema.sql`), with `-- atlas:txmode none` at the top outside the markers. In the pasted output, remove `IF NOT EXISTS` after `CREATE INDEX CONCURRENTLY` (`db-migration-workflow` skill); the test below ignores that difference. `TestDBOSMigrationsMatchModule` fails until the committed SQL matches the module, and names the number to print. These migrations have no counterpart in `schema.sql`; `atlas.hcl` keeps `migrate diff` from dropping the `dbos` schema.

A workflow that needs an admin, and the `workflow` subcommands that resolve it, are in the cloud-provisioning runbook `docs/runbooks/workflow-needs-admin.md`.

### Gemini A/B Evaluation Harness

See `internal/infrastructure/gcp/gemini/AGENTS.md`.

### Local test PostgreSQL (shared by every checkout)

All checkouts and worktrees share one server: the `postgres` container of `compose.yml` (project `liverty-music-backend`, port 15432). Each database test gets a database of its own from `testutil.NewDatabase`, so tests of different checkouts do not collide; the server itself is the shared part. A test of one migration (`migrationtest`) starts from `testutil.NewDatabaseAt(t, <version before it>)`, a copy of a template that holds the migrations up to that version, and applies only its own; do not replay the whole history in a test.

- `make test` runs `scripts/test-postgres.sh up`: it starts the container when it is not running, never recreates it (another checkout may be running tests on it), and fails when a `-c name=value` setting of `compose.yml` differs from the running server's. Then merge `origin/main` into the checkout; recreate the server (`docker compose up -d --force-recreate postgres --wait`) only when no test is running anywhere. A change to the server's options in `compose.yml` therefore needs that recreation once by whoever merges it.
- `make test-db-clean` drops the `testdb_tpl_*` templates and the databases that failed or killed tests left (their copies and `empty_*`) that are older than a day and have no session. Run it when no test is running; `DRY_RUN=1` lists what it would drop.
- A checkout that needs a server of its own sets `TEST_DB_PORT` to the port of a throwaway container you run yourself (`testutil.DatabasePort` and the scratch-database tests read it); `make test` then does not touch compose.

### Cloud SQL Access (dev and prod, via port-forward)

For integration tests use the local test PostgreSQL (previous section) instead.

See [docs/dev-db-access.md](docs/dev-db-access.md), which points to the cloud-provisioning runbook (ephemeral `db-proxy` Pod, personal IAM login, read-only).

## Review criteria (flag violations; quote the rule + link the existing code compared against)

- Handlers in `internal/adapter/rpc/` only map Proto↔Entity (via `internal/adapter/pb`) and call a UseCase — no business logic or repo access (cf. `follow_handler.go`).
- Errors crossing a layer carry an apperr code: repos via `toAppErr` (`rdb/errors.go`), external via `api.FromHTTP`. A bare `fmt.Errorf` across a boundary is a violation.
- A new handler MUST be registered in `internal/di/provider.go` in the correct list (admin vs consumer).
- Interfaces are defined where consumed (`internal/entity/`, `internal/usecase/`); impls in `infrastructure/`/`adapter/`.
- Every new column (timestamps included) maps to an entity field the spec defines; a column no spec requirement uses is a violation, and a creation-time column is named `create_time`, not a synonym.
- A write that checks a condition and then acts (a delete refused while a record exists, a create limited by a count) runs the check and the write in one transaction and locks the rows that the paths creating those records also lock (cf. `checkout_repo.go` `checkoutUserLockQuery`). A delete of dependent rows filters by the states the check allowed, so a row created after the check makes a RESTRICT foreign key fail instead of vanishing.
- A transaction that inserts a row referencing a parent that other paths lock (a TicketStock, a User) takes that parent's lock explicitly, in the documented order ("A change that depends on what it read"), before it locks anything that comes after the parent in that order. The INSERT's foreign-key check also locks the parent, but only at INSERT time, which may be out of order and forms a deadlock with a path that holds the parent and waits for the later rows (cf. `resale_listing_repo.go` `Create`, which takes `ticketStockLockQuery` right after `lockUserForCreate` and before the Order).
- A database conflict, a deadlock (SQLSTATE 40P01) or a serialization failure (40001), is Unavailable (`rdb/errors.go` `pgErrorCodes`): PostgreSQL has rolled back the whole transaction, and the caller retries it as any other Unavailable failure (a workflow step through its retry policy, the fan app through its interceptor). A repository never retries it in a loop of its own.
- A different filter is a different method (`ListByArtist`), not an optional parameter on an existing one; an optional value is a pointer (cf. `VenueRepository.GetByListedName` `adminArea *string`), never `""` or `0` meaning "absent".
- A setting the app depends on has no default: it is `required:"true"` or in the non-local `requireSet` list of `pkg/config`, so startup outside `ENVIRONMENT=local` stops and names the missing variable. A workload's duties follow `API_WORKLOAD`, never the presence of a credential, and a deployed environment never falls back to a no-op adapter, stub or empty value (backend#572: admin refunds were silently off in prod). Secrets flow ESC → Pulumi → GSM → ESO; never create a GSM secret by hand.
- A usecase test stubs its ports with the mockery mocks in `mocks/`; a hand-written fake does not grow behaviour the real implementation lacks.

</agent-rules>
