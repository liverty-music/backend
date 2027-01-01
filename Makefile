.PHONY: lint lint-schema check-event-catalog modernize fix mocks refresh-aaguid-names test test-db-clean test-integration test-stripe-e2e check pre-commit pre-push

# Every binary links both the Pocket Sign and the Zitadel SDKs, which register
# the same protobuf extension number; protobuf panics at init unless this is
# set. The Dockerfile and the k8s ConfigMaps set the same value for the
# deployed binaries (see the Dockerfile comment); tests of packages that link
# the DI graph need it too.
export GOLANG_PROTOBUF_REGISTRATION_CONFLICT := ignore

# GATE_LOCK: in a commit or push gate, the local hooks pass a command here that
# runs its arguments while no other gate runs a heavy command (dotfiles
# .claude/hooks/gate-lock.sh). Elsewhere it is empty. Nearly every command of a
# gate here keeps several CPUs busy, so `pre-push` takes the lock once for all of
# them, and scripts/pre-commit.sh once it knows that a Go package changed. With
# one turn for each command, a push queued behind the other gates five times and
# took 15 minutes (2027-01-02).

# golangci-lint is installed as the official release binary, the method its
# docs recommend (https://golangci-lint.run/docs/welcome/install/local/); a
# go.mod `tool` install is unsupported upstream. This is the single version pin
# for local runs, the pre-commit hook and CI, and Renovate updates it (see the
# custom manager in renovate.json). The versioned file name makes a bump
# reinstall on the next `make lint`.
GOLANGCI_LINT_VERSION := v2.16.0
GOLANGCI_LINT := bin/golangci-lint-$(GOLANGCI_LINT_VERSION)

## lint: format check + static analysis (matches CI)
## --allow-serial-runners: wait for a golangci-lint of another worktree; by default
## it fails with "parallel golangci-lint is running".
lint: $(GOLANGCI_LINT)
	@echo "==> Checking gofmt..."
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	@echo "==> Running go vet..."
	go vet -tags=integration ./...
	@echo "==> Running golangci-lint..."
	$(GOLANGCI_LINT) run --allow-serial-runners --timeout=3m --build-tags=integration ./...

# The install script is taken from the same tag as the binary, and it verifies
# the release tarball against the release's checksums. It downloads without a
# retry, so the whole install is tried three times.
$(GOLANGCI_LINT):
	@echo "==> Installing golangci-lint $(GOLANGCI_LINT_VERSION)..."
	@rm -rf bin/.golangci-lint-tmp
	@for try in 1 2 3; do \
		curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/$(GOLANGCI_LINT_VERSION)/install.sh | sh -s -- -b bin/.golangci-lint-tmp $(GOLANGCI_LINT_VERSION); \
		if [ -x bin/.golangci-lint-tmp/golangci-lint ]; then exit 0; fi; \
		echo "golangci-lint install failed (try $$try of 3)" >&2; \
		if [ $$try -lt 3 ]; then sleep $$((try * 2)); fi; \
	done; exit 1
	mv bin/.golangci-lint-tmp/golangci-lint $@
	@rm -rf bin/.golangci-lint-tmp

## lint-schema: check schema.sql against design policies
lint-schema:
	bash scripts/lint-schema.sh

## check-event-catalog: fail when an analytics event constant is missing from
## the catalogue on specification's main (CI). EVENT_CATALOG=<URL or file>
## reads another copy, e.g. a specification branch not yet merged.
check-event-catalog:
	go run ./scripts/check-event-catalog $(if $(EVENT_CATALOG),-catalog $(EVENT_CATALOG))

## modernize: check that code uses modern Go idioms (go fix). Only what go fix
## prints on stdout is a difference: the go command also writes notices to stderr.
modernize:
	@echo "==> Checking go fix modernizers..."
	@out=$$(go fix -diff ./...) && test -z "$$out" || { printf '%s\n' "$$out"; echo "go fix failed, or the code above needs it: run 'go fix ./...'"; exit 1; }

## mocks: regenerate the testify mocks listed in .mockery.yml (mockery v3)
mocks:
	go tool mockery

## refresh-aaguid-names: rewrite the vendored passkey provider names (names only)
## from passkeydeveloper/passkey-authenticator-aaguids; review the diff
refresh-aaguid-names:
	go run ./scripts/refresh-aaguid-names

## fix: auto-apply go fix modernizers, then format
fix:
	@echo "==> Applying go fix modernizers..."
	go fix ./...
	go fix ./...
	gofmt -w .

## test: unit tests with local DB (docker compose). Each database test gets a
## copy of a template database that the tests build with the atlas CLI
## (internal/testutil/database.go), so atlas must be on PATH. The PostgreSQL is
## shared by every checkout: it is started when it is not running and never
## recreated (scripts/test-postgres.sh).
test:
	scripts/test-postgres.sh up
	go test ./...

## test-db-clean: drop the test templates and the databases that failed or killed
## tests left, unused for a day (run it when no test is running)
test-db-clean:
	scripts/test-postgres.sh clean

## test-integration: integration tests (DB must already be running)
## Pass GOTEST_FLAGS for CI-specific options (e.g., coverage)
## The database privilege test analyses the whole program in one goroutine;
## under the race detector it takes several times as long and finds no race, so
## its files are built without it and run here on their own.
test-integration:
	go test -tags=integration -race -timeout=5m $(GOTEST_FLAGS) ./...
	go test -count=1 -timeout=5m ./internal/testutil/dbprivilege/

## test-stripe-e2e: opt-in Stripe SANDBOX (test-mode) end-to-end — NO real money.
## Requires a test-mode key in STRIPE_SECRET_KEY (rk_test_…/sk_test_…); charges use
## test cards and fake balances. Runs the ④ authorize→capture integration test and
## the Connect settlement money-out PoC (self-provisions its recipient account),
## the follow plan story (test clocks, test PostgreSQL), every ticket story with its
## workflows, then the dispute cases against the workflow
## worker and the test PostgreSQL.
## See docs/stripe-sandbox-e2e.md for setup and what each leg verifies.
test-stripe-e2e:
	scripts/test-postgres.sh up
	STRIPE_INTEGRATION_TEST=1 STRIPE_CONNECT_POC=1 \
		go test -count=1 -v -timeout 30m -run 'Integration|Settlement_PoC' ./internal/infrastructure/payment/
	STRIPE_INTEGRATION_TEST=1 \
		go test -count=1 -v -timeout 20m -parallel 4 -run 'Story|LotteryPipeline' ./internal/infrastructure/database/rdb/
	STRIPE_INTEGRATION_TEST=1 \
		go test -count=1 -v -timeout 20m -run 'Integration' ./cmd/worker/

## check: full local pre-commit check (lint + schema lint + test)
check: lint lint-schema modernize test

## pre-commit: the commit hook's checks, lint and test of the changed packages
## only (scripts/pre-commit.sh)
pre-commit: $(GOLANGCI_LINT)
	GOLANGCI_LINT=$(GOLANGCI_LINT) scripts/pre-commit.sh

## pre-push: the push hook's checks, the whole of `make check`
pre-push:
	$(GATE_LOCK) $(MAKE) check
