# ADR-0021 — Worker on demand: Cloud Run service, Cloud Tasks and Cloud Scheduler

| Field | Value |
|---|---|
| Status | **Accepted** (2026-12-27, owner decision) |
| Date | 2026-12-27 |
| Related | [ADR-0001](0001-stack.md), [docs/modules/auth.md](../modules/auth.md), [runbooks/deploy-gcp.md](../runbooks/deploy-gcp.md), [threat-model-CT-worker-on-demand](../security/threat-model-CT-worker-on-demand.md) |
| Owner | architect |

## Context

The worker (`backend/cmd/worker`) was planned as an always-on Cloud Run worker pool
(1 vCPU, 512 MiB) that polls its jobs on tickers under a leader lock. That one instance was
the largest line of the launch budget (about 55 USD a month per environment), while its jobs
need a few minutes of CPU a day. The owner asked for a cheaper launch (2026-12-23).

The tightest job is the auth email delivery (every 5 seconds): it sends the sign-up codes.
Cloud Scheduler fires at most once a minute, so a plain schedule would make a person wait up
to a minute for the code. Register and resend must not send the email in the request: their
response time must not depend on whether the address holds an account (MODULE-auth §4).
A background goroutine in the API is not reliable either, because Cloud Run throttles the CPU
of a scale-to-zero service once the response is sent.

## Decision

1. The worker also runs as a private Cloud Run **service** (`WORKER_MODE=http`) that scales
   to zero. `POST /jobs/{name}` runs one registered job once, with its timeout, under a
   per-job PostgreSQL advisory lock (a concurrent call answers `skipped`). Only the jobs
   invoker service account may call it; Cloud Run IAM checks the Google OIDC token, so the
   application holds no token-verification code. Poll mode stays the default for local dev.
2. After every successful register or resend, the API **always** creates one Cloud Task that
   calls `POST /jobs/auth_email_delivery`, whether or not an email was queued, so the timing
   stays uniform. A failed kick is logged and the request still succeeds. The API calls the
   Cloud Tasks REST API with its metadata-server token: no new dependency.
3. Cloud Scheduler calls the other jobs on their cadence (reminders and subscriptions
   reconcile every 5 minutes, key re-seal every 15, records purge hourly, RevenueCat events
   purge daily) and sweeps the email outbox every minute for anything a kick missed.
4. Cloud Tasks and Cloud Scheduler are not offered in `northamerica-south1`; both live in
   `us-south1` (Dallas). Their requests carry no payload and no personal data: the worker
   in Mexico reads the outbox and the database. Data residency (ADR-0001) is unchanged.
5. Launch sizing: production Cloud SQL `db-f1-micro` and API minimum instances 0, both
   variables, raised when traffic asks for it.

## Consequences

- Estimated cost: about 15–25 USD a month in production and 12–15 USD in staging, instead
  of about 145 and 70 USD.
- A sign-up code arrives in about 1–2 seconds; the worst case (kick lost) is the next
  one-minute sweep.
- The worker's first request after idle pays a cold start (a few seconds), invisible to users
  because no user waits on the worker.
- New moving parts: a Cloud Tasks queue, scheduler jobs and an invoker service account, all
  in Terraform. Their failure modes (queue down, scheduler paused) degrade to delayed jobs,
  never to lost data: the outbox and every job are idempotent and resumable.
- The `subscription_worker_absent` alert and the worker runbook read the service's logs
  instead of the pool's.
- Accepted review deviations: HTTP concurrency is 4 while six jobs are scheduled; overlapping
  jobs may wait/retry, and the worker DB pool still bounds connections. The AC1 test table
  omits pending-unchanged/new-code and several resend branches; the kick-after-success
  structure covers those paths, as recorded in the security review.
