package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authusecase "github.com/romodevx/kontla/backend/internal/auth/usecase"
	keyrotation "github.com/romodevx/kontla/backend/internal/keyrotation/usecase"
	"github.com/romodevx/kontla/backend/internal/platform/clock"
	"github.com/romodevx/kontla/backend/internal/platform/config"
	"github.com/romodevx/kontla/backend/internal/platform/logging"
	"github.com/romodevx/kontla/backend/internal/platform/pgdb"
	"github.com/romodevx/kontla/backend/internal/platform/worker"
	reminders "github.com/romodevx/kontla/backend/internal/reminders/usecase"
)

func lookupFrom(env map[string]string) config.Lookup {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

func TestRun_refusesAnInvalidConfiguration(t *testing.T) {
	err := run(t.Context(), lookupFrom(map[string]string{}), &bytes.Buffer{})

	require.ErrorContains(t, err, "APP_ENV is required")
}

func TestWorkerPort_defaultsAndValidates(t *testing.T) {
	port, err := workerPort(lookupFrom(map[string]string{}))
	require.NoError(t, err)
	assert.Equal(t, defaultWorkerPort, port)

	port, err = workerPort(lookupFrom(map[string]string{"PORT": "9090"}))
	require.NoError(t, err)
	assert.Equal(t, 9090, port)

	_, err = workerPort(lookupFrom(map[string]string{"PORT": "0"}))
	require.ErrorContains(t, err, "PORT")
}

func TestWorkerListenAddressBindsDevOnlyToLoopback(t *testing.T) {
	assert.Equal(t, "127.0.0.1:8080", workerListenAddress(config.EnvDev, 8080))
	assert.Equal(t, ":8080", workerListenAddress(config.EnvStaging, 8080))
}

func TestServeHTTP_startsOnListenerAndShutsDown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var registry worker.Registry
	require.NoError(t, registry.Register(httpTestJob{}, time.Minute))
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- runHTTPMode(ctx, listener, &registry, httpTestLocker{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	response, err := http.Post("http://"+listener.Addr().String()+"/jobs/example", "text/plain", nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, readResponseBody(t, response))
	require.NoError(t, response.Body.Close())
	cancel()

	select {
	case err := <-serveResult:
		assert.NoError(t, err)
	case <-time.After(workerShutdownTimeout + time.Second):
		t.Fatal("HTTP server did not shut down")
	}
}

func TestHTTPWriteTimeoutUsesLongestRegisteredJob(t *testing.T) {
	var registry worker.Registry
	require.NoError(t, registry.Register(longerHTTPTestJob{}, 3*time.Minute))
	require.NoError(t, registry.Register(longHTTPTestJob{}, 7*time.Minute))

	assert.Equal(t, 7*time.Minute+workerWriteTimeoutMargin, httpWriteTimeout(&registry))
	assert.GreaterOrEqual(t, workerReadHeaderTimeout, time.Second)
	assert.GreaterOrEqual(t, workerReadTimeout, time.Second)
	assert.GreaterOrEqual(t, workerIdleTimeout, time.Second)
}

type longHTTPTestJob struct{}

func (longHTTPTestJob) Name() string              { return "long_example" }
func (longHTTPTestJob) Interval() time.Duration   { return 10 * time.Minute }
func (longHTTPTestJob) Run(context.Context) error { return nil }

type longerHTTPTestJob struct{}

func (longerHTTPTestJob) Name() string              { return "longer_example" }
func (longerHTTPTestJob) Interval() time.Duration   { return 5 * time.Minute }
func (longerHTTPTestJob) Run(context.Context) error { return nil }

type httpTestJob struct{}

func (httpTestJob) Name() string              { return "example" }
func (httpTestJob) Interval() time.Duration   { return time.Minute }
func (httpTestJob) Run(context.Context) error { return nil }

type httpTestLocker struct{}

func (httpTestLocker) TryLock(context.Context, string) (func(), bool, error) {
	return func() {}, true, nil
}

func readResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}

func TestRun_refusesAnUnparsableDatabaseURL(t *testing.T) {
	env := map[string]string{"APP_ENV": "dev", "DATABASE_URL": "postgres://%zz", "AUTH_OUTBOX_KEY": randomHex(t)}

	err := run(t.Context(), lookupFrom(env), &bytes.Buffer{})

	require.ErrorIs(t, err, pgdb.ErrInvalidDSN)
	assert.NotContains(t, err.Error(), "%zz")
}

// Outside dev the role check needs the database: one that is unreachable at
// boot keeps the worker from starting (fail closed).
func TestRun_outsideDevRefusesToStartWithAnUnverifiedRole(t *testing.T) {
	env := map[string]string{
		"APP_ENV":                 "staging",
		"DATABASE_URL":            "postgres://kt_worker@127.0.0.1:1/kontla?sslmode=verify-full&connect_timeout=1",
		"PUSH_TOKEN_ENC_KEY":      randomHex(t),
		"PUSH_TOKEN_INDEX_PEPPER": randomHex(t),
		"AUTH_OUTBOX_KEY":         randomHex(t),
		"EMAIL_PROVIDER":          "resend",
		"RESEND_API_KEY":          "re_" + randomHex(t),
		"EMAIL_FROM":              "no-reply@kontla.com",
		"EMAIL_DOMAIN":            "kontla.com",
	}

	err := run(t.Context(), lookupFrom(env), &bytes.Buffer{})

	require.ErrorContains(t, err, "refusing to start")
}

// In dev the worker starts before its database; with nothing to lead it
// campaigns, logs the failure and stops cleanly on shutdown.
func TestRun_inDevStartsAndStopsWithoutADatabase(t *testing.T) {
	env := map[string]string{
		"APP_ENV":         "dev",
		"DATABASE_URL":    "postgres://kt_worker@127.0.0.1:1/kontla?sslmode=disable&connect_timeout=1",
		"AUTH_OUTBOX_KEY": randomHex(t),
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var logs bytes.Buffer

	err := run(ctx, lookupFrom(env), &logs)

	require.NoError(t, err)
	assert.Contains(t, logs.String(), `"msg":"worker started"`)
	assert.Contains(t, logs.String(), `"msg":"worker stopped"`)
	assert.Contains(t, logs.String(), `"msg":"leader election failed"`)
}

// testWiring is newJobs' wiring over an unreachable pool (building the jobs
// needs no database), with the fixture outbox key and the given reminder keys.
func testWiring(t *testing.T, keys config.Reminders) jobWiring {
	t.Helper()
	pool, err := pgdb.Open("postgres://kt_worker@127.0.0.1:1/kontla?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	return jobWiring{
		pool: pool, logger: logging.New(&bytes.Buffer{}, nil), push: reminders.DisabledPushSender{},
		reminderKeys: keys, outbox: testOutboxKeys(t), email: config.EmailProvider{Provider: "log"}, env: config.EnvDev,
		now: clock.NewFixed(time.Date(2026, time.May, 14, 10, 5, 0, 0, clock.Location())),
	}
}

// The records purge (M9-08) and the auth email delivery are registered
// unconditionally: retention does not depend on any module flag (PLAN
// decision 5), and an auth email queued before module_auth was turned off is
// still delivered.
func TestNewRegistry_registersThePurgeAndTheAuthEmailDelivery(t *testing.T) {
	reg, err := newRegistry(testWiring(t, config.Reminders{}))

	require.NoError(t, err)
	assert.Equal(t, []string{"records_purge", "auth_email_delivery", "key_reseal", "revenuecat_events_purge"}, reg.Names(), "dev without push token keys: no reminder job")
}

// With the push token keys (required outside dev) the reminder job (M9-06)
// is registered too; it checks module_reminders on every run.
func TestNewRegistry_registersTheReminders(t *testing.T) {
	reg, err := newRegistry(testWiring(t, testReminderKeys(t)))

	require.NoError(t, err)
	assert.Equal(t, []string{"records_purge", "auth_email_delivery", "reminders", "key_reseal", "revenuecat_events_purge"}, reg.Names())
}

// The subscriptions purge runs whatever the module's configuration (retention is
// owed for rows already stored); the reconcile job only once module_subscriptions is
// configured with its kt_webhook pool (ADR-0019 D2/D4).
func TestNewRegistry_registersTheSubscriptionJobsWhenConfigured(t *testing.T) {
	w := testWiring(t, testReminderKeys(t))
	w.subscriptions = config.Subscriptions{
		Enabled: true, Mode: "fake", FakeBaseURL: "http://127.0.0.1:1", ProjectID: "proj_dev",
		EntitlementID: "pro", AcceptedEnvironments: []string{"SANDBOX"},
	}
	w.subscriptionPool = w.pool

	reg, err := newRegistry(w)

	require.NoError(t, err)
	assert.Equal(t, []string{"records_purge", "auth_email_delivery", "reminders", "key_reseal", "revenuecat_events_purge", "subscriptions_reconcile"}, reg.Names())
}

// newJobs pairs each production job with its own per-run timeout (M9-11
// refactor: the pairing is data now, so a swap must not go unnoticed).
func TestNewJobs_pairsEachJobWithItsTimeout(t *testing.T) {
	jobs, err := newJobs(testWiring(t, testReminderKeys(t)))

	require.NoError(t, err)
	got := map[string]time.Duration{}
	for _, j := range jobs {
		got[j.job.Name()] = j.timeout
	}
	assert.Equal(t, map[string]time.Duration{
		"records_purge":           recordsPurgeTimeout,
		"auth_email_delivery":     authusecase.DeliveryRunTimeout,
		"reminders":               remindersTimeout,
		"key_reseal":              keyrotation.RunTimeout,
		"revenuecat_events_purge": subscriptionsPurgeTimeout,
	}, got)
}

// The worker opens the auth emails the API sealed: without AUTH_OUTBOX_KEY it
// refuses to start, in every environment (config.LoadAuthOutbox).
func TestRun_requiresTheOutboxKey(t *testing.T) {
	env := map[string]string{
		"APP_ENV":      "dev",
		"DATABASE_URL": "postgres://kt_worker@127.0.0.1:1/kontla?sslmode=disable&connect_timeout=1",
	}

	err := run(t.Context(), lookupFrom(env), &bytes.Buffer{})

	require.ErrorContains(t, err, "AUTH_OUTBOX_KEY")
}

// Outside dev the worker needs the push token keys to open the tokens the
// API sealed: missing ones refuse the start (config.LoadReminders).
func TestRun_outsideDevRequiresThePushTokenKeys(t *testing.T) {
	env := map[string]string{
		"APP_ENV":      "staging",
		"DATABASE_URL": "postgres://kt_worker@127.0.0.1:1/kontla?sslmode=verify-full&connect_timeout=1",
	}

	err := run(t.Context(), lookupFrom(env), &bytes.Buffer{})

	require.ErrorContains(t, err, "PUSH_TOKEN_ENC_KEY")
}
