# pgledger-service

A Go HTTP service and demo UI for a PostgreSQL [double-entry ledger](https://en.wikipedia.org/wiki/Double-entry_bookkeeping). The SQL ledger engine is based on [pgr0ss/pgledger](https://github.com/pgr0ss/pgledger); its MIT license notice is retained in this repository. The vendored `scoville/pgsql-ulid` helpers retain their separate BSD 3-Clause notice in `vendor/scoville-pgsql-ulid/LICENSE`.

## Why pgledger

Ledgers are a fundamental building block of any software that deals with money. It’s incredibly important to know what money is where, how it got there, and what it’s for. Yet most companies build their own internal ledger from scratch.

`pgledger` is a reusable ledger implementation that works across projects and programming languages. There is no application-level code; the entire thing is implemented in PostgreSQL tables, functions, and views. The application just calls SQL functions and queries data via SQL views.

Furthermore, since `pgledger` lives entirely in PostgreSQL, it allows transactional guarantees with the rest of the application. Do some work, write to the ledger, and it all commits or doesn't atomically.

For more in-depth information and rationale, check out these blog posts:

- [Ledger Implementation in PostgreSQL](https://pgrs.net/2025/03/24/pgledger-ledger-implementation-in-postgresql/)
- [A Ledger In PostgreSQL Is Fast!](https://pgrs.net/2025/05/16/pgledger-in-postgresql-is-fast/)
- [Double-Entry Ledgers: The Missing Primitive in Modern Software](https://pgrs.net/2025/06/17/double-entry-ledgers-missing-primitive-in-modern-software/)

## Installation

The ledger implementation is currently in a single file: [pgledger.sql](/pgledger.sql). But it also relies on some helper ULID/UUID functions from [scoville/pgsql-ulid](https://github.com/scoville/pgsql-ulid) (see [#IDS](#ids) for more information). I vendored the helpers in this repository for simplicity and compatibility (in case the pgsql-ulid library changes).

To install, run the following SQL files using whatever database migration tool or method you prefer:
1. First run the SQL files from the vendored [scoville/pgsql-ulid](vendor/scoville-pgsql-ulid):
    - [vendor/scoville-pgsql-ulid/ulid-to-uuid.sql](vendor/scoville-pgsql-ulid/ulid-to-uuid.sql)
    - [vendor/scoville-pgsql-ulid/uuid-to-ulid.sql](vendor/scoville-pgsql-ulid/uuid-to-ulid.sql)
3. Then, run [pgledger.sql](/pgledger.sql)

You can see an example in the `justfile` using `docker` and `psql`: [justfile#L13-L20](https://github.com/pgr0ss/pgledger/blob/ee38f40a9b45ab24b5c0cc0c12cfb7150499a55a/justfile#L13-L20)

## Usage

### What this project adds

The upstream `pgledger` project provides the PostgreSQL ledger engine: its tables, views, stored functions, account locking, idempotency handling, examples, and database-focused test suite. This fork keeps that SQL ledger as its accounting core and adds an optional Go HTTP API, payment-intent lifecycle, an embedded browser demo, API-level race tests, and a separate HTTP load-check tool. It also adds a container build and CI job for the API image. These additions exercise the existing database guarantees through a service interface; they do not replace the ledger's SQL enforcement.

### Optional Go HTTP API

The repository also includes a small HTTP service that calls the PostgreSQL ledger functions and serves a lightweight demo page at [http://localhost:8080](http://localhost:8080). The page includes a concurrency race test that sends simultaneous transfers through the API. For the example of five accepted and five rejected requests, use a source account with a `100.00` balance and overdrafts blocked, select a destination account, and run ten requests for `20.00` each. The database integration test can be run with `cd go; mise exec -- go test ./cmd/pgledger-api -run '^TestConcurrentTransfersRespectBalanceConstraintHTTP$' -count=1`; it makes the same 10-request race and asserts the accepted/rejected counts, balances, and versions. Run the API from the repository root with `just api`. It listens on `127.0.0.1:8080` by default so it is reachable only from the local machine; set `LISTEN_ADDR` to change the address. Set `DATABASE_URL` to choose a PostgreSQL connection string. When `DATABASE_URL` is unset, it uses the same local connection settings as the Go integration tests, including `POSTGRES_PORT`.

For deployment, configure `PGLEDGER_HTTP_USER` and `PGLEDGER_HTTP_PASSWORD` to enable HTTP Basic Auth for the page and API. Set `PGLEDGER_REQUIRE_AUTH=true` to make credentials mandatory and to require an explicit TLS-enabled `DATABASE_URL` with `sslmode=require`, `verify-ca`, or `verify-full`; startup fails if any are missing. Point `DATABASE_URL` at a dedicated demo database, keep credentials in the host’s secret manager, and terminate HTTPS at a trusted reverse proxy. Set `PGLEDGER_WEBHOOK_ENCRYPTION_KEY` to enable the webhook delivery loop in the API process; use the same key when creating endpoints with `pgledger-admin`. The API limits account creation and transfer writes to a burst of 30 requests and a refill rate of 120 requests per minute per client; reads are not rate limited. It uses the first valid `X-Forwarded-For` address, so deploy behind a trusted proxy that sets that header. The limiter is in-memory and per instance; use a shared limiter store if deploying multiple instances. The container honors the platform-provided `PORT` and binds to `0.0.0.0`; local `go run` stays bound to `127.0.0.1:8080` unless `LISTEN_ADDR` is set. The container image requires auth and a database URL at startup. Build it with `docker build -f Dockerfile.api -t pgledger-api .`. The `.dockerignore` file excludes local environment files. GitHub Actions builds this image on pushes and pull requests but does not publish it. Apply the ULID and pgledger SQL files to the dedicated database before starting the container. Do not publish the unauthenticated local configuration.

Keep the demo database separate from development data and use the API write limiter in addition to the hosting provider’s network-level protections. Basic Auth is a shared access gate; anyone given those credentials can use the demo. The API should only be reachable through the HTTPS host or reverse proxy.

### Hosted demo

The live demo is available at [pgledger-api-demo.onrender.com](https://pgledger-api-demo.onrender.com). It is hosted on Render's free web-service plan and connected to a dedicated Neon PostgreSQL database. HTTP Basic Auth protects the page and API; credentials are shared directly with interviewers on request and are not stored in this repository. The free instance can spin down while idle, so its first response may take 50 seconds or longer. The demo writes permanent, append-only ledger records; use fictional data only.

Cloud verification on 2026-11-09: ten concurrent transfers of `20.00` from a `100.00` overdraft-blocked account produced five accepted transfers and five ledger rejections. The source ended at `0.00` (version 10) and the destination at `100.00` (version 11). A read-only reconciliation scan afterward reported zero violations across all eight checks. The test records remain in the demo database.

The API is a Go service built with Docker, not a Node application; the root `package.json` is for Neon CLI configuration and does not define an `npm run build` script. Render's successful Docker build and the Go CI workflow are the relevant build checks.

`POST /v1/accounts` accepts `name`, `currency`, optional `allow_negative_balance`, optional `allow_positive_balance`, and optional `metadata`. `GET /v1/accounts` sorts by each account's latest transfer or creation time so recently used and newly created accounts appear first; `GET /v1/accounts/{id}` returns one account and its current balance; `GET /v1/accounts/{id}/entries` returns ledger entries. List and entry routes accept `limit` (default 100, maximum 200) and `offset`; entry pages contain the most recent entries in account-version order. `POST /v1/transfers` accepts `from_account_id`, `to_account_id`, `amount` as a decimal string, optional RFC 3339 `event_at`, optional `metadata`, and a required `Idempotency-Key` header. Keys are mandatory so API retries cannot silently create duplicate transfers; PostgreSQL remains the source of truth for matching, replay, and mismatched-key rejection. Amounts are strings so clients can avoid floating point rounding. `GET /healthz` checks database connectivity.

Payment intents are an application layer above the ledger. Apply `go/cmd/pgledger-api/migrations/001_payment_intents.sql` after `pgledger.sql`, then apply `002_merchant_ownership.sql`. `POST /v1/payment-intents` accepts the account IDs and decimal amount, and requires `Idempotency-Key`; it creates a `pending` intent without moving funds. `GET /v1/payment-intents/{id}` reads its current state. `POST /v1/payment-intents/{id}/confirm` atomically posts one ledger transfer and marks the intent `succeeded`; repeating confirmation returns the existing terminal state. A ledger business rejection marks it `failed`. `POST /v1/payment-intents/{id}/cancel` changes a pending intent to `cancelled`; succeeded, failed, and cancelled intents cannot be cancelled. The ledger transfer uses a stable intent-derived idempotency key, so retries cannot post the same payment twice. This is a payment-flow simulator; it does not connect to a card processor or handle real payment credentials.

Live smoke test on the protected Render demo: creating an intent and retrying with the same idempotency key returned the same intent ID; confirming it twice returned the same ledger transfer ID; the final intent status was `succeeded`. The smoke test posted one real `0.01` transfer to the demo ledger, so this record remains in the database. This verifies the API flow against the deployed service and Neon database; it is not a card-network or processor integration test.

#### Merchant-scoped API

Migration `002_merchant_ownership.sql` adds merchants, customers, merchant API keys, account ownership, and merchant ownership on payment intents. Migration `003_webhooks_outbox.sql` adds webhook endpoints, an event outbox, and delivery records. Existing data is assigned to a legacy demo merchant. Existing Basic Auth routes stay scoped to that legacy demo tenant. New merchant routes use a merchant API key, and merchant reads/writes are scoped to the authenticated merchant. Keys are random, shown once by the admin command, and stored only as SHA-256 hashes. `merchant` keys can read and write; `viewer` keys are read-only.

Provision a merchant and its first key after applying both migrations:

```powershell
Set-Location C:\Pg_ledger\pgledgercx\go
$env:DATABASE_URL = 'postgres://pgledger:pgledger@localhost:5432/pgledger?sslmode=disable'
mise exec -- go run ./cmd/pgledger-admin create-merchant --name 'Example Shop'
```

The command prints the merchant ID and plaintext API key once. Save the key in a secret manager. To issue a replacement key, use `create-key --merchant-id <id> --role merchant` (or `viewer`); revoke an exposed or old key with `revoke-key --key-id <key-id>`. Remove the temporary `DATABASE_URL` from the shell after provisioning.

Merchant endpoints require `Authorization: Bearer plmk_<key-id>.<secret>`:

- `GET /v1/merchant/profile` returns the authenticated merchant ID, display name, and key role so a client can present the correct merchant and read-only experience.
- `POST /v1/merchant/customers` creates a customer from `external_id` and `name`; `GET /v1/merchant/customers` lists only that merchant's customers.
- `POST /v1/merchant/accounts` creates an owned account and optionally accepts `customer_id`; `GET /v1/merchant/accounts`, `GET /v1/merchant/accounts/{id}`, and `GET /v1/merchant/accounts/{id}/entries` return only accounts and entries owned by that merchant.
- `POST /v1/merchant/transfers` only transfers between accounts owned by the authenticated merchant and requires `Idempotency-Key`.
- `POST /v1/merchant/payment-intents` accepts the payment fields plus optional `customer_id`; `GET /v1/merchant/payment-intents` lists that merchant's history. Read, confirm, and cancel routes use the same ownership checks as their `/v1/payment-intents` counterparts.
- `GET /v1/merchant/webhook-deliveries` lists only this merchant's recent event deliveries, including status, attempt count, response code, and last error.

The legacy ledger playground remains available at `/`. The merchant workspace is available at `/merchant.html`; it accepts an existing merchant API key, then shows that merchant's accounts, customers, payment intents, ledger entries, and webhook delivery history. It can create accounts and customers, create pending payment intents, and confirm or cancel pending intents. The key is held only in page memory and cleared on disconnect or reload; it is not written to browser storage. Use a test key, and do not enter production keys on shared computers. Key creation and revocation remain admin operations through `pgledger-admin`, not browser actions. This is a payment-flow simulator and does not contact a card processor.

#### Signed webhook delivery

Apply `003_webhooks_outbox.sql` after migrations `001` and `002`. A database trigger records `payment_intent.created`, `payment_intent.succeeded`, `payment_intent.failed`, and `payment_intent.cancelled` events in the same transaction as each payment-intent insert or status change. Matching delivery rows are created in that transaction too. A separate worker sends the stored JSON payload as an HTTPS POST, signed with HMAC-SHA256. The receiver gets `X-Pgledger-Event`, `X-Pgledger-Delivery`, and `X-Pgledger-Signature: t=<unix-seconds>,v1=<hex>` headers. Signatures are computed over `<timestamp>.<raw-request-body>`; receivers should compare signatures in constant time and reject timestamps outside a short replay window.

The worker uses PostgreSQL row locking so multiple worker processes do not claim the same delivery at once. It retries failures with exponential backoff (1, 2, 4... seconds, capped at 15 minutes), up to eight attempts; exhausted deliveries become `failed`. This is at-least-once delivery: if the receiver accepts an event but the worker loses its connection before recording success, a retry can send that event again. Receivers should deduplicate by `X-Pgledger-Delivery` or the event `id`. The worker follows no redirects and resolves destinations itself, rejecting private, loopback, and link-local IP addresses to reduce SSRF risk.

Set `PGLEDGER_WEBHOOK_ENCRYPTION_KEY` to a base64-encoded random 32-byte key in the admin and worker environments. Keep it outside the repository and back it up securely: without it, existing endpoint secrets cannot be decrypted. For example, in PowerShell:

```powershell
$bytes = New-Object byte[] 32
[Security.Cryptography.RandomNumberGenerator]::Fill($bytes)
$env:PGLEDGER_WEBHOOK_ENCRYPTION_KEY = [Convert]::ToBase64String($bytes)
```

Create an endpoint from the Go module directory. The endpoint must use HTTPS, and the signing secret is printed once; provide it to the receiver through a secret manager:

```powershell
Set-Location C:\Pg_ledger\pgledgercx\go
$env:DATABASE_URL = 'postgres://pgledger:pgledger@localhost:5432/pgledger?sslmode=disable'
mise exec -- go run ./cmd/pgledger-admin create-webhook --merchant-id <merchant-id> --url https://receiver.example/webhooks/pgledger
```

When `PGLEDGER_WEBHOOK_ENCRYPTION_KEY` is set, the API runs the delivery loop in its own process. This is convenient for a small, single-instance demo and avoids provisioning a separate worker. For larger or always-on deployments, run one or more standalone workers alongside the API:

```powershell
mise exec -- go run ./cmd/pgledger-webhook-worker --interval 1s
```

Revoke a destination using `pgledger-admin revoke-webhook --endpoint-id <endpoint-id>`. Delivery status is visible in the merchant workspace after refresh. Revoking an endpoint marks its undelivered work as failed rather than leaving it queued.

The dashboard is a UI for the merchant API, not a human sign-in system. Deployments with Basic Auth still require those demo credentials to load the site, followed by a merchant API key to access merchant-scoped data. OAuth/OIDC user login and a self-service key-management screen are not implemented.

#### Failure demonstrations

The local PostgreSQL integration tests cover payment-intent idempotency and repeated confirmation, concurrent transfers against an overdraft-blocked account, terminal failed and cancelled intent behavior, signed webhook retry after an HTTP 503, and reconciliation detection of manually altered account balances. Run the intent failure/cancellation scenario with `cd go; mise exec -- go test ./cmd/pgledger-api -run '^TestPaymentIntentFailureAndCancellationHTTP$' -count=1`; run the reconciliation tamper scenario with `cd go; mise exec -- go test ./cmd/pgledger-reconcile -run '^TestCollectReportDetectsAccountBalanceTampering$' -count=1`. These tests write deliberately test-scoped records; run them only against the local development/test database, never against the hosted demo or production data.

The idempotent payment-intent retry, repeated confirmation, concurrent overdraft protection, clean reconciliation scan, and merchant data isolation have also been exercised. Migrations `002_merchant_ownership.sql` and `003_webhooks_outbox.sql` were tested on a disposable Neon branch and applied atomically to the dedicated hosted Neon branch on 2026-12-12. The API starts its co-hosted delivery loop only when `PGLEDGER_WEBHOOK_ENCRYPTION_KEY` is configured; until then, the hosted schema is ready but webhook delivery is not enabled. On the free web plan, deliveries pause while the service sleeps and resume after it wakes. The sample hosted service remains a payment-flow simulator and does not connect to a card processor.

For the local Compose database, apply the migration from the repository root with:

```powershell
docker compose exec --no-TTY postgres psql -U pgledger -d pgledger -v ON_ERROR_STOP=1 -f /code/go/cmd/pgledger-api/migrations/001_payment_intents.sql
docker compose exec --no-TTY postgres psql -U pgledger -d pgledger -v ON_ERROR_STOP=1 -f /code/go/cmd/pgledger-api/migrations/002_merchant_ownership.sql
docker compose exec --no-TTY postgres psql -U pgledger -d pgledger -v ON_ERROR_STOP=1 -f /code/go/cmd/pgledger-api/migrations/003_webhooks_outbox.sql
```

Example transfer request:

```sh
curl -X POST http://localhost:8080/v1/transfers \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: payment-123' \
  -d '{"from_account_id":"pgla_…","to_account_id":"pgla_…","amount":"12.34"}'
```

Create endpoints return `201`; read endpoints return `200`. Replaying a payment-intent creation with the same key and request returns `200`; using that key with a different request returns `409`. Errors use a JSON `error` field: `400` for malformed requests, `404` when a resource does not exist, `409` for an invalid state transition, `422` when the ledger rejects a transfer, and `503` when the database cannot serve a request.

To measure the HTTP path against local PostgreSQL data, start the API with a higher write limit in the API terminal, then run the load checker from a second terminal. The default limit (30-request burst, 120 requests per minute) stays enabled unless explicitly overridden.

```powershell
Set-Location C:\Pg_ledger\pgledgercx\go
$env:PGLEDGER_WRITE_RATE_LIMIT_PER_MINUTE = '60000'
$env:PGLEDGER_WRITE_RATE_LIMIT_BURST = '10000'
mise exec -- go run ./cmd/pgledger-api
```

In a second PowerShell window:

```powershell
Set-Location C:\Pg_ledger\pgledgercx\go
mise exec -- go run ./cmd/pgledger-api-performance --duration 10s --workers 20 --amount 1.00
```

The tool creates two dedicated hot accounts, sends transfers through the HTTP API for the requested duration, and reports throughput plus average, p95, and p99 latency. It then checks that both account versions match the successful transfer count and that their balances sum to zero. Each successful request appends permanent ledger records, so use a local database you can reset. Do not raise the limiter settings on the public deployment. This measures the API path and is separate from `just performance_check`, which exercises the database functions directly.

One local run on Windows 11 with PostgreSQL 18 in Docker Desktop (2026-11-09) used 20 workers for 10 seconds and completed 6,956 successful transfers: 689.3 transfers/second, 28.917 ms average latency, 76.182 ms p95, and 152.67 ms p99. The local API limiter was configured for 60,000 requests per minute with a 10,000-request burst for this benchmark. The tool reported zero failed requests, both account versions were 6,956, and the ending balances summed to zero. Treat this as one local sample, not a capacity guarantee; hardware, database settings, and contention affect results.

### Reconciliation worker

The separate read-only worker periodically checks ledger consistency. Run a one-time scan with `cd go; mise exec -- go run ./cmd/pgledger-reconcile --once`, or run continuous scans with `cd go; mise exec -- go run ./cmd/pgledger-reconcile --interval 10s`. It reads the base ledger tables in one read-only `REPEATABLE READ` transaction and reports JSON with the check names, violation counts, and up to five example IDs. The one-time command exits nonzero if it finds violations. The continuous command writes a `CRITICAL` log message on violations; connect those logs to an alerting service to page an operator.

Checks cover positive finite transfers and distinct accounts, the expected equal-and-opposite entry pair for every transfer, orphan entries, account balance/version totals, per-account version and balance chains, account balance policies, currency consistency, and global signed-entry conservation. For a production deployment, use a dedicated database role with `SELECT` access only to the three ledger tables; the worker also opens each scan as read-only. Example role grants:

```sql
CREATE ROLE pgledger_auditor NOLOGIN;
GRANT USAGE ON SCHEMA public TO pgledger_auditor;
GRANT SELECT ON pgledger_accounts, pgledger_transfers, pgledger_entries TO pgledger_auditor;
CREATE ROLE pgledger_audit_login LOGIN IN ROLE pgledger_auditor;
```

Set the audit login password through your secret manager. This worker detects inconsistent ledger state; it does not provide cryptographic tamper evidence against an administrator who can alter both the ledger and its history. These are full-table checks, so measure their cost and move to incremental scans plus periodic full scans as the ledger grows.

`pgledger` is primarily a set of functions and views. The ledger is appended via functions (such as creating accounts and transfers) and is queried via views (which present the underlying tables in friendly ways).

For more detailed usage guides, check out the [examples](examples) directory. Each sql file is executable, and its output is stored in the corresponding `.sql.out` file. This file allows you to read the comments, the sql commands, and the output of those commands in one place.

Set up your accounts:

```sql
select id from pgledger_create_account('account_1', 'USD'); -- save this as account_1_id
select id from pgledger_create_account('account_2', 'USD'); -- save this as account_2_id
```

Create transfers:

```sql
select * from pgledger_create_transfer($account_1_id, $account_2_id, 12.34);
select * from pgledger_create_transfer($account_1_id, $account_2_id, 56.78);
```

See updated balances:

```sql
select name, balance, version from pgledger_accounts_view where id = $account_2_id;

   name    | balance | version
-----------+---------+---------
 account_2 |   69.12 |       2
```

See ledger entries:

```sql
select created_at, account_version, amount, account_previous_balance, account_current_balance from pgledger_entries_view where account_id = $account_2_id order by id;

          created_at           | account_version | amount | account_previous_balance | account_current_balance
-------------------------------+-----------------+--------+--------------------------+-------------------------
 2025-04-28 04:24:50.787722+00 |               1 |  12.34 |                     0.00 |                   12.34
 2025-04-28 04:24:53.25815+00  |               2 |  56.78 |                    12.34 |                   69.12
(2 rows)
```

### Transfer Amounts

A transfer amount must be a positive finite number. `0`, negative numbers, `NULL`, `NaN`, `Infinity`, and `-Infinity` are all rejected, and a rejected transfer changes nothing:

```sql
select * from pgledger_create_transfer($account_1_id, $account_2_id, 0);

ERROR:  Amount (0) must be a positive finite number
```

The direction of the movement comes from the from/to accounts, not from the sign of the amount.

### Batch Ordering

`pgledger_create_transfers` applies its requests in array order, and each account's balance constraints are checked after each request rather than at the end of the batch. The order of requests within a batch is therefore significant: the same set of requests can succeed in one order and be rejected in another.

For example, take an account `y` which does not allow a negative balance, plus accounts `x` and `z` which do (the default), all starting at a zero balance:

```sql
select id from pgledger_create_account('y', 'USD', allow_negative_balance => false); -- save this as y_id
```

Moving money into `y` before moving it out succeeds:

```sql
select * from pgledger_create_transfers(($x_id, $y_id, 10), ($y_id, $z_id, 10));
```

The same two requests in the opposite order are rejected, because `y` dips below zero after the first request:

```sql
select * from pgledger_create_transfers(($y_id, $z_id, 10), ($x_id, $y_id, 10));

ERROR:  Account (id=pgla_01JTVST7XAES5BXHWZN4KR4VEZ, name=y) does not allow negative balance
```

A rejected call leaves the ledger unchanged, so none of the transfers or entries from the batch are recorded.

### Composability

One of the nice things about SQL is that everything is composable. For example, the `pgledger_create_transfer` function only returns the fields from the `pgledger_transfers_view`:

```sql
select * from pgledger_create_transfer('pgla_01KBE8WV6PE2BSZHVKDD5TSEBZ', 'pgla_01KBE8WV6QESATM17SHW189Q0H', 10)

               id                |         from_account_id         |          to_account_id          | amount |          created_at           |           event_at            | metadata
---------------------------------+---------------------------------+---------------------------------+--------+-------------------------------+-------------------------------+----------
 pglt_01KBEAA5SBF2RRXQ6FYE914X39 | pgla_01KBE8WV6PE2BSZHVKDD5TSEBZ | pgla_01KBE8WV6QESATM17SHW189Q0H |     10 | 2025-12-02 01:19:58.250398+00 | 2025-12-02 01:19:58.250398+00 | [NULL]
(1 row)
```

But if you want other fields, you can still do it in a single query by using common table expressions (CTEs) and joining to other views or tables:

```sql
with transfer as (
    select * from pgledger_create_transfer('pgla_01KBE8WV6PE2BSZHVKDD5TSEBZ', 'pgla_01KBE8WV6QESATM17SHW189Q0H', 10)
)
select
    t.id,
    fa.name as from_account_name,
    ta.name as to_account_name,
    t.amount
from transfer t
join pgledger_accounts_view fa on t.from_account_id = fa.id
join pgledger_accounts_view ta on t.to_account_id = ta.id;

               id                | from_account_name |  to_account_name  | amount
---------------------------------+-------------------+-------------------+--------
 pglt_01KBEAFECDFNFBD8AP4TAYR0JJ | user1.external    | user1.receivables |     10
(1 row)
```

Another example is creating transfers by account name, instead of by id:

```sql
select * from pgledger_create_transfer(
    (select id from pgledger_accounts_view where name = 'user1.external'),
    (select id from pgledger_accounts_view where name = 'user1.available'),
    10
);

               id                |         from_account_id         |          to_account_id          | amount |          created_at           |           event_at            | metadata
---------------------------------+---------------------------------+---------------------------------+--------+-------------------------------+-------------------------------+----------
 pglt_01KBEAMRZ3E75T92F61E3941J9 | pgla_01KBE8WV6PE2BSZHVKDD5TSEBZ | pgla_01KBE8WV6QFFA9HJVQQFSZWY69 |     10 | 2025-12-02 01:25:45.569722+00 | 2025-12-02 01:25:45.569722+00 | [NULL]
(1 row)
```

And of course you can make functions for these if you prefer:

```sql
create or replace function pgledger_create_transfer_by_names(
    from_account_name text,
    to_account_name text,
    amount numeric
) returns setof pgledger_transfers_view
as $$
    select * from pgledger_create_transfer(
        (select id from pgledger_accounts_view where name = from_account_name),
        (select id from pgledger_accounts_view where name = to_account_name),
        amount);
$$ language sql;

select * from pgledger_create_transfer_by_names('user1.external', 'user1.available', 50);

               id                |         from_account_id         |          to_account_id          | amount |          created_at           |           event_at            | metadata
---------------------------------+---------------------------------+---------------------------------+--------+-------------------------------+-------------------------------+----------
 pglt_01KBETH5T2EX0847VRPMAZJA0W | pgla_01KBET086CEM1RKFXA68GKP17V | pgla_01KBET086DFHGTDQPSP5V6DFXK |     50 | 2025-12-02 06:03:24.864397+00 | 2025-12-02 06:03:24.864397+00 | [NULL]
(1 row)
```

### Event Timestamp

Transfers take an optional `event_at`, which should be used to record when the ledgerable event occurred if it is not now. For example, if you are recording ledger transfers in response to webhooks (such as money arriving in your bank account), then you can set the `event_at` to be the timestamp from the webhook.

If `event_at` is not provided, it is defaulted to `now()`, the same as the `created_at`:

```sql
-- No explicit event_at, so event_at == created_at:
select created_at, event_at from pgledger_create_transfer($account_1_id, $account_2_id, 12.34);

          created_at           |           event_at
-------------------------------+-------------------------------
 2025-07-02 23:35:56.666739+00 | 2025-07-02 23:35:56.666739+00

-- With explicit event_at:
select created_at, event_at from pgledger_create_transfer($account_1_id, $account_2_id, 12.34, '2025-07-01T12:34:56Z');

          created_at           |        event_at
-------------------------------+------------------------
 2025-07-02 23:36:16.511164+00 | 2025-07-01 12:34:56+00

-- Or with the => syntax:
select created_at, event_at from pgledger_create_transfer($account_1_id, $account_2_id, 12.34, event_at => '2025-07-01T12:34:56Z');
```

The `event_at` provides extra information in the ledger about when the real-world events happened, which may be far in the past. And it can help when querying entries for a defined time period.

For example, let's say you have a ledger account which represents a real-world bank account. When the bank sends you webhooks, you record ledger transfers. The ledger account history should match the bank account history.

Now say that on July 1 at 12:05 am you receive a webhook that money arrived in the account on June 30 at 11:55 pm. You record the ledger transfer, but the `created_at` is now `2025-07-01T00:05:00Z`. When you get the June bank statement, it will include this transfer, but when you query your ledger for transfers in June, it will not.

This is where even though you received the webhook on July 1, it should contain the timestamp of the event itself, so you can set that as the `event_at` in the ledger transfer. Now, when comparing ledger transfers or entries against the bank statement, you can query for all transfers where the `event_at` is in June, not the `created_at`:

```sql
select * from pgledger_entries_view
where account_id = $account_id
and event_at >= '2025-06-01'
and event_at < '2025-07-01'
order by event_at;
```

### Idempotency

Transfers support idempotent calls by passing in an `idempotency_key`. Reusing the same key will return the existing transfer rather than creating a new one:

```sql
-- First call creates a new transfer
select id, amount from pgledger_create_transfer($account_1_id, $account_2_id, 12.34, idempotency_key => 'a-random-uuid');

               id                | amount
---------------------------------+--------
 pglt_01M5N5ZGRREWESEAZR8GBF95Y6 |  12.34
(1 row)

-- Second call reusing the idempotency_key returns the existing transfer
select id, amount from pgledger_create_transfer($account_1_id, $account_2_id, 12.34, idempotency_key => 'a-random-uuid');

               id                | amount
---------------------------------+--------
 pglt_01M5N5ZGRREWESEAZR8GBF95Y6 |  12.34
(1 row)
```

A retry with the same `idempotency_key` must use the same arguments, with `pgledger_create_transfers` requests in the same order (see [Batch Ordering](#batch-ordering)), or an error will be returned:

```sql
select id, amount from pgledger_create_transfer($account_2_id, $account_1_id, 43.21, idempotency_key => 'a-random-uuid');

ERROR:  Idempotency key (a-random-uuid) was already used with a different request
```

PostgreSQL has several [transaction isolation levels](https://www.postgresql.org/docs/current/transaction-iso.html). Under Read Committed (the default), concurrent calls with the same `idempotency_key` will wait for each other, and the later ones will return the transfers created from the first call if the requests match. Under Repeatable Read or Serializable, the later calls cannot see transfers created after the start of their own transaction snapshot. So instead of returning the existing transfers, the call will fail and should be re-tried in a new transaction.

For more examples, see: [examples/idempotency.sql.out](examples/idempotency.sql.out)

### Currencies

Each account is single currency. If you want to maintain balances in multiple currencies, use multiple accounts.

An exchange between two currencies will use 4 accounts, including 2 system or liquidity accounts (one for each currency). That way, the total debits and credits for each currency still add up to 0. For example, say a user has a USD and an EUR account:

```sql
select id from pgledger_create_account('user1.USD', 'USD');
select id from pgledger_create_account('user1.EUR', 'EUR');
```

You'll also need system or liquidity accounts for each currency:

```sql
select id from pgledger_create_account('liquidity.USD', 'USD');
select id from pgledger_create_account('liquidity.EUR', 'EUR');
```

Now, to transfer between the user's USD and EUR accounts, you create 2 simultaneous transfers (totalling 4 entries, 2 in each currency). You can use the `pgledger_create_transfers` function to create multiple transfers in a single call:

```sql
select * from pgledger_create_transfers(($user1_usd, $liquidity_usd, '10.00'), ($liquidity_eur, $user1_eur, '9.26'));
```

For a more detailed example, see: [examples/multi-currency.sql.out](examples/multi-currency.sql.out)

### IDs

IDs for all tables are represented as prefixed [ULIDs](https://github.com/ulid/spec), such as `pgla_01JTVST7XAES5BXHWZN4KR4VEZ` for a ledger account and `pglt_01JTVR1WKXEKCRG7N6YD7XCZA6` for a ledger transfer.

These prefixed ULIDs have the following benefits:

- The prefix makes it easy to see what kind of ID it is, so you are less likely to use the wrong kind of ID
- The values are monotonically increasing, which means the IDs are generated in sorted order
- ULIDs can be converted into UUIDs, so there can be future optimizations where we store the underlying values as UUIDs instead of TEXT to save space
- ULIDs have a nicer format than UUIDs (e.g. URL safe and shorter)

For more info about prefixed ULIDs as IDs, check out this blog post: [ULID Identifiers and ULID Tools Website](https://pgrs.net/2023/01/10/ulid-identifiers-and-ulid-tools-website/).

ULIDs are generated by first generating a [UUIDv7](<https://en.wikipedia.org/wiki/Universally_unique_identifier#Version_7_(timestamp_and_random)>) (time-based, ordered UUID) and then converting that to a ULID via the SQL functions from https://github.com/scoville/pgsql-ulid (included in the [vendor](vendor) directory).

### Historical Balances

Each entry row records the previous and current balance for the account. This means you can look up historical account balances by finding the most recent row before the desired time. Order by `account_version` rather than `created_at` to find that row, since every entry written by one `pgledger_create_transfers` call shares a `created_at`, so an account touched more than once in a batch has several entries with the same timestamp. In contrast, `account_version` monotonically increases and says which came last.

There's an example test to show this behavior:

https://github.com/pgr0ss/pgledger/blob/c793f2195be7b15774271dc59f91c3abb9ccfb5b/go/test/db_test.go#L650-L698

### Performance

Performance is a notoriously hard thing to measure, since different usage patterns and different hardware can yield very different results. I have been iterating on a script in this repository to help measure performance: [performance_check.go](go/performance_check.go), so this may be a good starting point if you want to measure performance in your own setup. The numbers included below are only a guideline.

Here are some baseline performance numbers on my M3 Macbook Air, with a vanilla, unoptimized PostgreSQL. I set up PostgreSQL with:

```bash
brew install postgresql@18
brew services start postgresql@18
```

The script can be configured with different numbers of workers and accounts. Each worker runs a loop where it picks 2 accounts at random and creates a transfer between them. To simulate a scenario where there isn't much account contention, we can ensure there are many more accounts than workers. That way, concurrent workers rarely try to transfer between the same accounts. For example:

```bash
> go run performance_check.go --accounts=50 --workers=20 --duration=30s

Completed transfers: 406712
Elapsed time in seconds: 30.0
Database size before: 1751 MB
Database size after:  2051 MB
Database size growth in bytes: 314925056
Transfers/second: 13557.0
Milliseconds/transfer: 1.5
Bytes/transfer: 774
```

We can also simulate more account contention, where workers may need to wait on other workers currently using the same accounts:

```bash
> go run performance_check.go --accounts=10 --workers=20 --duration=30s

Completed transfers: 279179
Elapsed time in seconds: 30.0
Database size before: 2051 MB
Database size after:  2257 MB
Database size growth in bytes: 216203264
Transfers/second: 9305.9
Milliseconds/transfer: 2.1
Bytes/transfer: 774
```

We can also simulate passing unique idempotency_keys on every request to see the performance impact:

```bash
> go run performance_check.go --accounts=50 --workers=20 --duration=30s --idempotency-keys

Completed transfers: 344423
Elapsed time in seconds: 30.0
Database size before: 2361 MB
Database size after:  2673 MB
Database size growth in bytes: 327647232
Transfers/second: 11480.6
Milliseconds/transfer: 1.7
Bytes/transfer: 951
```

## Development

While the implementation of `pgledger` is all SQL, I do use various tools to help with the development:
- [Mise](https://mise.jdx.dev/) for managing tools and dependencies
- [Go](https://go.dev/) for writing tests
- [just](https://github.com/casey/just) for running tasks (e.g. `just check` to run the full suite of tests and linters)
- [uv](https://docs.astral.sh/uv/) for running [sqlfluff](https://github.com/sqlfluff/sqlfluff), the SQL formatter/linter written in Python
- [Docker Compose](https://docs.docker.com/compose/) for running PostgreSQL

If you're on MacOS, these tools can all be installed via [Homebrew](https://brew.sh/):

```bash
brew install mise docker-desktop

mise install
```

Then you can run PostgreSQL in a docker container:

```bash
docker compose up
```

PostgreSQL listens on port 5432 by default. To run multiple checkouts (e.g.
separate [git worktrees](https://git-scm.com/docs/git-worktree) or
[jj workspaces](https://docs.jj-vcs.dev/latest/working-copy/#workspaces)) against their own databases, set
`POSTGRES_PORT` in a `.env` file in the checkout, which both Docker Compose and
the tests pick up:

```bash
echo POSTGRES_PORT=5433 > .env
```

And run the full set of tests and linters with:

```bash
just check
```
