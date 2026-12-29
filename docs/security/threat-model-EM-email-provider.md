# Threat model — EM real email provider for auth emails (Resend)

Status: **Design review** (before EM-1 merge) · Date: 2026-12-28 · Scope: story EM, runbook
[auth §6 P-1](../runbooks/auth.md#6-enable-module_auth-in-a-shared-environment) ·
Level: **OWASP ASVS 5.0 L2** (the emails carry sign-up codes, so the controls of
[MODULE-auth](../modules/auth.md) and [ADR-0005](../adr/0005-rate-limits-in-postgres.md) apply). The security gate of story
EM records each acceptance criterion (AC) below as PASS / FAIL.

## System and trust boundaries

```
 API ──1 tx──▶ auth_email_outbox (sealed: address + code | notice)        PostgreSQL (MX)
                     │ claim (lease 2 min, SKIP LOCKED, ≤ 5 × 20 per run)
                     ▼
 Worker (Cloud Run, private ingress, worker SA) ── auth_email_delivery, run ≤ 5 s
   │ EmailSender port → infra/resend (net/http, no SDK)
   │ HTTPS POST api.resend.com/emails · Bearer RESEND_API_KEY · Idempotency-Key per row
   ▼
 Resend (US processor) ──SMTP, DKIM-signed as kontla.com──▶ recipient's mailbox
```

- **Assets:** the verification code and the address (leave Mexico for Resend); the
  `kontla.com` sending reputation and the trust users place in mail from it; the Resend API
  key; the monthly/daily send quota (sign-up availability).
- **Actors:** anonymous internet user (mail bombing, quota exhaustion); phisher spoofing
  `kontla.com`; attacker holding a leaked API key; network attacker between worker and
  Resend; project principal with some IAM; Resend itself (trusted to deliver, retains data).
- **Trust decision:** Resend is trusted for delivery and confidentiality under its DPA, not
  for availability. The worker is the **only** component that talks to Resend.

## STRIDE analysis

| # | STRIDE | Threat | Mitigations | ASVS 5.0 | Acceptance criteria |
|---|---|---|---|---|---|
| T1 | **Spoofing** | Phishing mail claiming to be Kontla (`From: no-reply@kontla.com`) from any server; look-alike codes mail | `kontla.com` verified in Resend with **SPF** (Resend include), **DKIM** (Resend key), **DMARC** `p=quarantine` → `p=reject` after 2 weeks of clean reports, `rua` mailbox; `EMAIL_FROM` must be on the verified domain; no `Reply-To` to third parties; templates say "Kontla nunca te pedirá tu contraseña ni el código por teléfono" | V12 (comm.), V6.3 | **AC1** `dig` checklist in runbook (SPF, DKIM, DMARC records present, DMARC policy noted) recorded before P-1 is ticked. **AC2** Config test: `EMAIL_FROM` whose address domain ≠ configured sending domain (or unparsable per RFC 5322) fails boot |
| T2 | **Spoofing / EoP** | **Leaked API key** = attacker sends unlimited mail as `kontla.com` (phishing with our DKIM), burns quota, reads sent-mail logs (addresses, bodies with codes) if the key has full access | Key created with **"Sending access" restricted to `kontla.com`** (cannot read emails, domains or keys); stored only in Secret Manager `kt-<env>-resend-api-key`; `secretAccessor` **only for the worker SA, on that secret** (never project-level, never the API SA); one key per environment; rotation every 90 days and on suspicion (runbook: create new key → new secret version → deploy worker → revoke old in Resend); Resend usage alert / sending anomaly checked weekly | V13.3 (secrets), V15.2 (least privilege) | **AC3** Terraform test: secret exists per env; its only `secretAccessor` member is the worker SA; API SA and project IAM have no accessor on it. **AC4** Terraform test: API service env has no `RESEND_API_KEY`; worker reads it via `secret_key_ref`, not a literal. **AC5** Runbook §EM rotation + revocation steps written; key permission "sending access, domain kontla.com" recorded as a gate check. **AC6** gitleaks clean; test fixtures generate keys at runtime (`re_` + random), none committed |
| T3 | **Tampering** | Request redirected or intercepted (proxy env, DNS, an HTTP redirect to another host) so the key and the code go elsewhere; body tampered | Base URL is a **compile-time constant** `https://api.resend.com` (not env-configurable outside tests); dedicated `http.Client` with `Proxy: nil`, TLS ≥ 1.2 with system roots, **`CheckRedirect` returns `http.ErrUseLastResponse`** (no redirect followed; a 3xx is a permanent error); request built with `json.Marshal` (no string concatenation, so a hostile display name cannot inject fields/headers) | V12.1, V12.3 | **AC7** Unit (httptest): server answering 302 to another httptest server → second server never hit, error permanent. **AC8** Unit: constructor rejects a non-`https` base URL (test hook only accepts `httptest` TLS). **AC9** Unit: body is exactly `{from,to,subject,html,text}`; a `To` with quotes/CRLF stays a JSON string, no header injection |
| T4 | **Tampering / DoS** | **Duplicate send**: a send that reached Resend but timed out, or whose settle failed, is retried after backoff or lease expiry → user gets two codes/two notices | `Idempotency-Key: auth-email/<outbox row id>` on every attempt of the same row (stable across retries and leases; not derived from address or code); Resend replays the first result within 24 h; `409` "concurrent request with same key" = retryable; any other `409` (key reused with a different body) = permanent and logged as a bug | V15.4 | **AC10** Unit: two calls for the same row id send the same `Idempotency-Key`; different rows differ; key contains no address/code. **AC11** Unit: 409 concurrent → retryable; 409 mismatched payload → permanent. **AC12** The `EmailSender` port carries the row id (port change covered by delivery_test fakes) |
| T5 | **Repudiation** | "I never got the code" / "Kontla sent me mail" cannot be checked without PII | On 2xx log only `provider_message_id` (Resend `id`, bounded, validated as UUID-like) with job name and kind-neutral counts; correlation with Resend's dashboard by id; no address, no hash, no subject | V16.2, V16.3 | **AC13** Log-capture test: successful send logs the message id and nothing from the request; malformed/oversized `id` not logged |
| T6 | **Information disclosure** | Code or address in our logs/errors (the job logs `slog.Any("error", sendErr)`), in Resend's response echoed into logs, in the subject (lock-screen previews), in tracking links; Resend dashboard keeps bodies (codes) | Errors are typed values with **status code + class only** (`retryable`/`permanent`); response body read through `io.LimitReader` (≤ 4 KiB) only to parse `id`/`name`, never logged or wrapped; code **never in the subject**; Spanish text + simple HTML, no images, no links; **open and click tracking disabled** on the domain; Resend data retention set to the minimum and listed in the privacy inventory | V14.2, V16.4 | **AC14** Unit: for 400/401/403/422/429/500 and a timeout, `err.Error()` contains neither the address, the code, the key, `Bearer`, nor the response body (server echoes them back in the test). **AC15** Template test: subject has no digits of the code; text and HTML contain the code exactly once; HTML has no `<img`, no `http` links, no tracking params. **AC16** Gate check: domain tracking off (screenshot/API output in runbook) |
| T7 | **Information disclosure (transfer)** | Address + code processed by a US company; LFPDPPP requires the transfer/remission to be disclosed | Resend acts as **encargado** (remission, DPA signed); privacy notice (OB10, P-5) names Resend, purpose (transactional auth email), country (US); no marketing use; data minimised to address, code, fixed template | V14.1 | **AC17** Privacy notice + data-flow doc list Resend (US) before P-1 is ticked (blocks enabling `module_auth`, not the code merge) |
| T8 | **DoS** | **Provider outage / throttling**: Resend down or answering 429 (team limit ~10 rps); a run sends up to 100 emails and burns their 5 attempts on 429 so legitimate codes are dropped; a hung connection eats the 5 s run | Per-send timeout **2 s** (`context.WithTimeout`) inside the run; timeouts, 5xx, 429 → retryable (existing backoff 30 s → 5 min, drop after 5 attempts); **on 429 or 5xx the run stops sending** (remaining claims released for retry without consuming an attempt where the queue allows, else retried with backoff) and honours `Retry-After`; client-side pacing ≤ 8 sends/s; 401/403 → permanent **and** an ERROR alert (key revoked/misconfigured = all mail failing) | V15.1, V16.3 | **AC18** Unit: slow server (3 s) → error within 2.1 s, retryable. **AC19** Unit: classification table 2xx/400/401/403/409/422/429/500/502/503/timeout/TLS error. **AC20** Delivery test: first 429 in a batch → no further sends in that run. **AC21** Monitoring: log-based alert on `auth email dropped` > 0 in 15 min and on any permanent 401/403 |
| T9 | **DoS (quota / mail bombing)** | Attacker registers or resends for many addresses to (a) flood one victim, (b) exhaust the Resend quota (free: 3,000/month and a daily cap) so nobody can sign up, (c) hurt domain reputation via bounces/complaints | Existing limits, verified: `register` and `resendVerification` **10/h per client network** (`adapter/http/limits.go`), shared **`auth_signup_email` 5/h per address** across register + resend (`usecase/limits.go`, D7), resend 60 s cooldown, D3 notice throttle per email; so one victim gets ≤ 5 auth mails/h. Quota: **paid plan (or confirmed free-tier daily cap) before launch**, Resend usage alert at 80 %, bounce/complaint suppression left on in Resend | V2.4, V15.1 | **AC22** Existing `signup_limits_test.go` cited; add a test that register + resend for one address share the 5/h budget. **AC23** Runbook: plan/quota and 80 % usage alert recorded per environment |
| T10 | **EoP / misconfig** | Worker outside `dev` boots with no provider and silently drops every code (today's `LogSender` behaviour), or dev code-logging sender runs in a shared env | Boot guard: `APP_ENV ≠ dev` and `RESEND_API_KEY` or `EMAIL_FROM` empty → worker **fails to start**; `dev` keeps `LogSender`; the API never constructs a sender | V13.1, V15.2 | **AC24** Config tests: {staging, prod, unknown env} × {missing key, missing from} → boot error naming the variable, not its value; dev without key → LogSender; prod with both → Resend adapter |

## Accepted risks (to be accepted by the owner)

- **R1 — Resend sees codes and addresses.** Inherent to any provider; bounded by the code's
  TTL and single use, the DPA and minimum retention.
- **R2 — Leaked sending key until revoked.** Restricted scope removes read access but not
  phishing with our DKIM; detection relies on Resend usage alerts and DMARC reports.
- **R3 — Quota exhaustion by a distributed attacker** within per-network limits can still
  delay sign-ups for the rest of the day/month; mitigated by plan size and alerts, not
  prevented.
- **R4 — DMARC starts at `quarantine`** for two weeks of reporting before `reject`.

## Gate

Story EM passes the security gate when AC1–AC24 are green (adapter unit tests with
`httptest`, config and delivery tests in CI, Terraform tests in `infra/`, runbook checks AC1,
AC5, AC16, AC17, AC23 recorded) and the owner accepts R1–R4. **BLOCK conditions:** the key
readable by any principal other than the worker SA (AC3/AC4); an error or log line carrying
the address, code or key (AC14); worker able to boot outside `dev` without a provider (AC24);
`module_auth` enabled before the privacy notice names Resend (AC17).
