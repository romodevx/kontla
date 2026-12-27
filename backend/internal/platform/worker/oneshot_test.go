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
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/jobs/example", strings.NewReader("ignored")))

	assert.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, response.Body.String())
	assert.Equal(t, 1, locker.unlockCalls)
}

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
