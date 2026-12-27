//go:build integration

package pgdb_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/platform/pgdb"
	"github.com/romodevx/kontla/backend/internal/platform/pgtest"
	"github.com/romodevx/kontla/backend/internal/platform/worker"
)

type integrationJob struct {
	started chan struct{}
	release chan struct{}
}

func (integrationJob) Name() string            { return "example" }
func (integrationJob) Interval() time.Duration { return time.Minute }
func (j integrationJob) Run(ctx context.Context) error {
	select {
	case j.started <- struct{}{}:
	default:
	}
	select {
	case <-j.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestAdvisoryJobLocker_serializesRequestsAndReleasesLock(t *testing.T) {
	database := pgtest.NewDatabase(t)
	pool := database.Connect(t, pgtest.RoleWorker)
	locker, err := pgdb.NewAdvisoryJobLocker(pool)
	require.NoError(t, err)
	job := integrationJob{started: make(chan struct{}, 1), release: make(chan struct{})}
	var registry worker.Registry
	require.NoError(t, registry.Register(job, time.Minute))
	handler, err := worker.NewOneShotHandler(&registry, locker, nil)
	require.NoError(t, err)

	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))
		close(firstDone)
	}()
	<-job.started

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))
	assert.Equal(t, http.StatusOK, second.Code)
	assert.JSONEq(t, `{"job":"example","status":"skipped"}`, second.Body.String())

	close(job.release)
	<-firstDone
	assert.Equal(t, http.StatusOK, first.Code)
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, first.Body.String())

	third := httptest.NewRecorder()
	handler.ServeHTTP(third, httptest.NewRequest(http.MethodPost, "/jobs/example", nil))
	assert.Equal(t, http.StatusOK, third.Code)
	assert.JSONEq(t, `{"job":"example","status":"ran"}`, third.Body.String())
}
