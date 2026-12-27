package worker_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/platform/worker"
)

type fakeLocker struct {
	ok          bool
	err         error
	unlockCalls int
}

func (l *fakeLocker) TryLock(context.Context, string) (func(), bool, error) {
	return func() { l.unlockCalls++ }, l.ok, l.err
}

type oneShotJob struct {
	name string
	run  func(context.Context) error
}

func (j oneShotJob) Name() string                  { return j.name }
func (oneShotJob) Interval() time.Duration         { return time.Minute }
func (j oneShotJob) Run(ctx context.Context) error { return j.run(ctx) }

func oneShotHandler(t *testing.T, job worker.Job, timeout time.Duration, locker *fakeLocker) http.Handler {
	t.Helper()
	var registry worker.Registry
	require.NoError(t, registry.Register(job, timeout))
	handler, err := worker.NewOneShotHandler(&registry, locker, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	return handler
}

func TestOneShotHandler_runsJobAndUnlocks(t *testing.T) {
	locker := &fakeLocker{ok: true}
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(context.Context) error { return nil }}, time.Second, locker)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))

	assert.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, response.Body.String())
	assert.Equal(t, 1, locker.unlockCalls)
}

func TestOneShotHandler_doesNotReadRequestBody(t *testing.T) {
	locker := &fakeLocker{ok: true}
	job := oneShotJob{name: "example", run: func(context.Context) error { return nil }}
	handler := oneShotHandler(t, job, time.Second, locker)
	body := &countingBody{Reader: strings.NewReader("ignored")}
	request := httptest.NewRequest(http.MethodPost, "/jobs/example", nil)
	request.Body = body
	request.ContentLength = 0
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Zero(t, body.reads, "the worker must not read the body")
}

func TestOneShotHandler_rejectsNonemptyRequestBody(t *testing.T) {
	locker := &fakeLocker{ok: true}
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(context.Context) error { return nil }}, time.Second, locker)
	request := httptest.NewRequest(http.MethodPost, "/jobs/example", strings.NewReader("payload"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assert.Equal(t, http.StatusRequestEntityTooLarge, response.Code)
	assert.Zero(t, locker.unlockCalls)
}

type countingBody struct {
	io.Reader
	reads int
}

func (b *countingBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (b *countingBody) Close() error { return nil }

func TestOneShotHandler_skipsWhenLocked(t *testing.T) {
	locker := &fakeLocker{ok: false}
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(context.Context) error { t.Fatal("job ran"); return nil }}, time.Second, locker)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))

	assert.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"job":"example","status":"skipped"}`, response.Body.String())
	assert.Zero(t, locker.unlockCalls)
}

func TestOneShotHandler_jobFailureAndPanicReturnFailedAndUnlock(t *testing.T) {
	for _, tt := range []struct {
		name string
		run  func(context.Context) error
	}{
		{name: "error", run: func(context.Context) error { return errors.New("failed") }},
		{name: "panic", run: func(context.Context) error { panic("broken") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			locker := &fakeLocker{ok: true}
			handler := oneShotHandler(t, oneShotJob{name: "example", run: tt.run}, time.Second, locker)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))
			assert.Equal(t, http.StatusInternalServerError, response.Code)
			assert.JSONEq(t, `{"job":"example","status":"failed"}`, response.Body.String())
			assert.Equal(t, 1, locker.unlockCalls)
		})
	}
}

func TestOneShotHandler_appliesJobTimeout(t *testing.T) {
	locker := &fakeLocker{ok: true}
	deadlineSeen := false
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(ctx context.Context) error {
		_, deadlineSeen = ctx.Deadline()
		return nil
	}}, time.Second, locker)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))

	assert.True(t, deadlineSeen)
	assert.Equal(t, http.StatusOK, response.Code)
}

func TestOneShotHandler_logsOutcomeDurationAndTriggerWithoutAuthorization(t *testing.T) {
	var logs strings.Builder
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var registry worker.Registry
	require.NoError(t, registry.Register(oneShotJob{name: "example", run: func(context.Context) error { return nil }}, time.Second))
	handler, err := worker.NewOneShotHandler(&registry, &fakeLocker{ok: true}, logger)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/jobs/example", nil)
	request.Header.Set("Authorization", "Bearer secret-token")
	request.Header.Set("X-CloudScheduler-JobName", "hourly-job")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assert.Contains(t, logs.String(), `"outcome":"ran"`)
	assert.Contains(t, logs.String(), `"duration_ms":`)
	assert.Contains(t, logs.String(), `"trigger":"scheduler"`)
	assert.NotContains(t, logs.String(), "secret-token")
}

func TestOneShotHandler_logsTaskTrigger(t *testing.T) {
	var logs strings.Builder
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var registry worker.Registry
	require.NoError(t, registry.Register(oneShotJob{name: "example", run: func(context.Context) error { return nil }}, time.Second))
	handler, err := worker.NewOneShotHandler(&registry, &fakeLocker{ok: true}, logger)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/jobs/example", nil)
	request.Header.Set("X-CloudTasks-TaskName", "task")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	assert.Contains(t, logs.String(), `"trigger":"task"`)
}

func TestOneShotHandler_logsSkippedOutcome(t *testing.T) {
	var logs strings.Builder
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var registry worker.Registry
	require.NoError(t, registry.Register(oneShotJob{name: "example", run: func(context.Context) error { t.Fatal("job must not run"); return nil }}, time.Second))
	handler, err := worker.NewOneShotHandler(&registry, &fakeLocker{ok: false}, logger)
	require.NoError(t, err)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/jobs/example", nil))

	assert.Contains(t, logs.String(), `"outcome":"skipped"`)
	assert.Contains(t, logs.String(), `"duration_ms":`)
	assert.Contains(t, logs.String(), `"trigger":"unknown"`)
}

func TestOneShotHandler_routesAndMethods(t *testing.T) {
	locker := &fakeLocker{ok: true}
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(context.Context) error { return nil }}, time.Second, locker)
	tests := []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodPost, "/jobs/missing", http.StatusNotFound},
		{http.MethodGet, "/jobs/example", http.StatusMethodNotAllowed},
		{http.MethodPost, "/jobs/example?ignored=value", http.StatusOK},
		{http.MethodPut, "/jobs/example", http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.method+tt.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tt.method, tt.path, nil))
			assert.Equal(t, tt.status, response.Code)
		})
	}
}

func TestOneShotHandler_writesResponseOnlyAfterJobReturns(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	locker := &fakeLocker{ok: true}
	handler := oneShotHandler(t, oneShotJob{name: "example", run: func(context.Context) error {
		close(started)
		<-release
		return nil
	}}, time.Second, locker)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))
		close(done)
	}()
	<-started
	assert.Empty(t, response.Body.String())
	close(release)
	<-done
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, response.Body.String())
}
