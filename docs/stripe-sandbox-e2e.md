# Stripe sandbox (test-mode) E2E

End-to-end checks for the ticket payment/issuance/settlement stack, run against a
Stripe **sandbox (test mode)**. **No real money moves** — charges use test cards
(`pm_card_visa`), balances are simulated, and `test`/`live` keys and data are
fully isolated. A `test`-mode key can never touch livemode.

## What it verifies

`make test-stripe-e2e` starts the test PostgreSQL and runs the opt-in suites in
`internal/infrastructure/payment/`, `internal/infrastructure/database/rdb/` and `cmd/worker/`:

| Suite | Leg | Asserts |
|---|---|---|
| `TestStripeCardAuthorizationProvider_Integration` (④) | authorize hold → confirm (test card) → capture / cancel | manual-capture hold model; a repeated capture or cancel succeeds from the PaymentIntent's status, without an idempotency key of ours; amount-mismatch verify rejects; an ordinary card is asked to authenticate |
| `TestStripeDisputes_Integration` | charge with a dispute test card → read → submit evidence or concede | the dispute port against real chargebacks and inquiries |
| `TestStripePayoutAccounts_Create_Integration` | create a recipient account | the account request the production adapter sends is accepted |
| `TestStripeSettlementPayouts_MoneyOut_Integration` | capture → transfer → refund → reversal | the production settlement adapter; skips when the sandbox has no account that can receive transfers |
| `TestWorker_StripeDisputes_Integration` (`cmd/worker`) | the workflow worker with its database → dispute test cards → the workflows the webhook starts | each dispute's status, the Order and the Settlement: contested, won and paid out, accepted, reviewed by an admin, inquiry, escalation, an inquiry refunded outside the platform, two disputes on one payment. The worker starts with the Prices and the billing portal configuration of the follow plan suite. It fails without a connected account that can receive transfers (the suites above provision one) and waits for the 5-minute release sweep. A fraud claim on a 3D-Secure-authenticated payment is not covered: no server call completes the authentication |
| `TestFollowPlanStory_Integration` | the story `stories/choose-a-follow-plan` with the follow plan usecase and the test PostgreSQL: a follow at the limit, paying for HALL (`pm_card_visa`), returning to LIVE HOUSE at the period end, a renewal that fails until Stripe ends the plan (`pm_card_chargeCustomerFail`), the daily cap of new follows | the tier and follows after each Stripe notice (the test starts the Sync workflow where the webhook would; the tier changes and Syncs run on the workflow runtime), the picks or the hype levels deciding which 30 follows remain, no second charge. Each paying fan's Customer sits on a test clock of its own, advanced past the period end and through Stripe's retries, and deleted at the end. It creates once, and finds again, a Product, two Prices (lookup keys `e2e_follow_plan_hall` and `e2e_follow_plan_arena`) and a billing portal configuration (metadata `e2e: follow-plan`). The ending of a plan needs the sandbox's failed-payment setting (Billing, Subscriptions and emails, "Manage failed payments") to cancel the subscription after the retries, as production does. The follow-limit sheet and the guest's sign-up are the frontend's tests |
| `TestFollowPlanRestrictedKey_Integration` | every request of the follow plan adapters, sent with `STRIPE_FOLLOW_PLAN_KEY`: a restricted key of the same sandbox with exactly the permissions of production's key | each request is allowed, and Stripe refuses that key a PaymentIntent, a Transfer and a Refund with 403. It skips while the key is not set |
| `TestLotteryPipeline_Integration` and every test named `Story` (`rdb`), of which `TestFirstComeStory_*`, `TestResaleStory_*`, `TestResaleDrawStory_*` and `TestReferralStory_*` use Stripe | the usecases with the test PostgreSQL → test cards, on the workflow runtime except in the lottery pipeline, which calls the workflows directly: a lottery entry's Confirm, a first-come purchase, a resale from the entry to the seller's refund, and an admin's refund of a cancelled event pressed twice at once | what Stripe holds after each: captured, cancelled or refunded once, and the matching entry, Order and Tickets |
| `TestStripeConnect_Settlement_PoC` (money-out) | self-provision JP recipient account → platform charge → transfer (`source_transaction`) → payout | separate charges & transfers; platform fee kept as the non-transferred remainder (no `application_fee_amount`); payout best-effort in test mode |

The ⑤ issuance logic (the `Issue` workflow → Order + N tickets → ticket-journey
PAID, idempotency, not-Won guard) is covered by the unit tests and the lottery
story tests on the workflow runtime (`make test`); this harness covers the
Stripe-facing legs those replace with a fake.

A card authorization asks 3D Secure of every card
(`request_three_d_secure: any`), and no server call can complete that
authentication. The tests therefore confirm their PaymentIntents with
`request_three_d_secure: automatic`, and one subtest confirms without that
override to check that an ordinary card is asked to authenticate.

## Environment sandboxes

Each context except production has its own Stripe sandbox; production uses the
live account. Keys live in env/secret vaults,
**never** in source.

| Context | Stripe account | Key location |
|---|---|---|
| test — local | `local` sandbox | shell env / gitignored `.env` |
| test — ci | `ci` sandbox | GitHub Actions repo secret `STRIPE_TEST_SECRET_KEY` |
| test — ci, with production's permissions | `ci` sandbox | Pulumi ESC `liverty-music/prod` `pulumiConfig.stripeTestFollowPlanKey` → GitHub Actions repo secret `STRIPE_TEST_FOLLOW_PLAN_KEY` |
| dev | `dev` sandbox | Pulumi ESC → GSM → ESO (`pulumi env set liverty-music/dev pulumiConfig.stripeSecretKey`) |
| prod | none: production uses the live account `pannpers.dev` (since 2026-12-26) | Pulumi ESC → GSM → ESO (`pulumi env set liverty-music/prod pulumiConfig.stripeSecretKey`) |

> **Every deployed environment needs Stripe.** Outside `ENVIRONMENT=local` the API
> refuses to start without `STRIPE_SECRET_KEY` and `STRIPE_WEBHOOK_SIGNING_SECRET`, so
> dev has its own `dev` sandbox. The Pulumi stack of each environment registers that
> environment's webhook endpoint with `pulumiConfig.stripeWebhookAdminKey` and stores
> the returned signing secret in GSM. Locally, verify webhook handling by forwarding
> events with the Stripe CLI (below) instead of pointing Stripe at a deployed URL.

> A previous revision of this file said accounts are capped at one sandbox until business
> verification, and advised pointing every environment at a single shared sandbox. That no
> longer applies: the named `local`, `ci` and `dev` sandboxes all exist.

## Get a restricted key

In the sandbox's API keys page (`dashboard.stripe.com/<acct>/test/apikeys`), create a
**restricted key** with **Write** on: PaymentIntents, Charges and Refunds, Payment
Disputes, Transfers, Payouts, and the **Connect** section (covers connected-account
create + Persons + External Accounts); **Read** on Balance. The follow plan story
also needs **Write** on Products, Prices, Customers, PaymentMethods, Subscriptions,
Subscription Schedules, Invoices, Customer portal and Test clocks; it first reads each
and fails naming every one the key lacks. A key without Payment
Disputes fails the dispute suite with 403, and one without Accounts v2 fails the
payout account suite. Copy the `rk_test_…` once (shown only at creation).

`TestFollowPlanRestrictedKey_Integration` needs a second restricted key,
`STRIPE_FOLLOW_PLAN_KEY`, with exactly the permissions of production's backend key:
**Write** on Customers, Subscriptions and Customer portal; **Read** on Prices, Invoices
and PaymentIntents; everything else, and every permission in connected accounts, None.
When a new Stripe request makes this test fail, the same permission has to be added to
production's key before the request is released.

## Run

```bash
# local
export STRIPE_SECRET_KEY=rk_test_…          # test-mode restricted key
make test-stripe-e2e                        # every opt-in suite

# money-out PoC only, with the optional payout leg
STRIPE_CONNECT_POC=1 STRIPE_CONNECT_POC_PAYOUT=1 STRIPE_SECRET_KEY=rk_test_… \
  go test -run Settlement_PoC -v ./internal/infrastructure/payment/

# reuse a pre-onboarded connected account instead of self-provisioning
STRIPE_CONNECT_ACCOUNT=acct_… …
```

The suites are opt-in: with no key set they `t.Skip`, so `make check` and CI stay
network-free.

## Exercise inbound webhooks locally

The suites above drive Stripe outbound (charge, transfer, payout). The inbound half —
refund/dispute events reaching `StripeWebhookHandler`, and the idempotency of a repeated
delivery — needs Stripe to call us. To check a local change, forward events to the local
webhook server with the Stripe CLI:

```bash
# Terminal 1 — run the API server; the webhook listener binds :9090
make run   # or however you start the server locally

# Terminal 2 — forward sandbox events to it. The CLI prints a whsec_... on startup;
# export it so the handler can verify signatures, then restart the server.
stripe listen --api-key rk_test_… \
  --forward-to localhost:9090/stripe-webhook \
  --events charge.refunded,charge.dispute.created,charge.dispute.funds_withdrawn,\
charge.dispute.closed,radar.early_fraud_warning.created,transfer.created,transfer.reversed,payout.paid,payout.failed

# Terminal 3 — fire an event, twice, to check idempotency
stripe trigger charge.dispute.created --api-key rk_test_…
```

Notes:

- `stripe listen` mints its **own** signing secret, unrelated to the one Pulumi provisions
  for prod. Put it in `STRIPE_WEBHOOK_SIGNING_SECRET` for the local run only.
- With that variable unset the handler returns 503 by design, so an empty `whsec_` is a
  configuration mistake, not a silent pass.
- Replaying the same event must not double-refund or double-reverse — that is the
  idempotency leg of `ticket-settlement-and-payout` §6.1.
