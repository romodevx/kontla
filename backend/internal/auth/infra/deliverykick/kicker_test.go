package deliverykick_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/auth/infra/deliverykick"
	"github.com/romodevx/kontla/backend/internal/platform/clock"
)

type mutableClock struct{ now time.Time }

func (c *mutableClock) Now() time.Time { return c.now }

func TestKicker_postsQueueRoutedTaskAndCachesMetadataToken(t *testing.T) {
	metadataCalls, taskCalls := 0, 0
	var gotBody []byte
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metadataCalls++
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "Google", r.Header.Get("Metadata-Flavor"))
		_, _ = io.WriteString(w, `{"access_token":"access-1","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer metadata.Close()
	tasks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		taskCalls++
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v2/projects/p/locations/l/queues/q/tasks", r.URL.Path)
		assert.Equal(t, "Bearer access-1", r.Header.Get("Authorization"))
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer tasks.Close()
	clk := &mutableClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	kicker, err := deliverykick.New(deliverykick.Config{
		Queue: "projects/p/locations/l/queues/q", TargetURL: "https://worker.example/jobs/auth_email_delivery",
		TasksBaseURL: tasks.URL + "/v2", MetadataBaseURL: metadata.URL, HTTPClient: tasks.Client(), Clock: clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	require.NoError(t, err)

	kicker.Kick(t.Context())
	kicker.Kick(t.Context())

	assert.Equal(t, 1, metadataCalls)
	assert.Equal(t, 2, taskCalls)
	assert.JSONEq(t, `{"task":{"httpRequest":{"httpMethod":"POST","url":"https://worker.example/jobs/auth_email_delivery"}}}`, string(gotBody))
}

func TestKicker_refreshesTokenBeforeExpiry(t *testing.T) {
	metadataCalls := 0
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		metadataCalls++
		_, _ = io.WriteString(w, `{"access_token":"access","expires_in":120}`)
	}))
	defer metadata.Close()
	tasks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer tasks.Close()
	clk := &mutableClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	kicker, err := deliverykick.New(deliverykick.Config{
		Queue: "projects/p/locations/l/queues/q", TargetURL: "https://worker.example/jobs/auth_email_delivery",
		TasksBaseURL: tasks.URL + "/v2", MetadataBaseURL: metadata.URL, HTTPClient: tasks.Client(), Clock: clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	require.NoError(t, err)
	kicker.Kick(t.Context())
	clk.now = clk.now.Add(61 * time.Second)
	kicker.Kick(t.Context())
	assert.Equal(t, 2, metadataCalls, "token is refreshed 60 seconds before expiry")
}

func TestKicker_logsOnlyStatusForTaskFailure(t *testing.T) {
	var logged strings.Builder
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"ya29.metadata-secret","expires_in":3600}`)
	}))
	defer metadata.Close()
	tasks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "private response body ana@example.mx deadbeef Bearer ya29.secret 123456")
	}))
	defer tasks.Close()
	kicker, err := deliverykick.New(deliverykick.Config{
		Queue: "projects/p/locations/l/queues/q", TargetURL: "https://worker.example/jobs/auth_email_delivery",
		TasksBaseURL: tasks.URL + "/v2", MetadataBaseURL: metadata.URL, HTTPClient: tasks.Client(), Clock: clock.NewFixed(time.Now()),
		Logger: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	require.NoError(t, err)
	kicker.Kick(t.Context())
	assert.Contains(t, logged.String(), "403")
	for _, secret := range []string{"private response body", "ana@example.mx", "deadbeef", "123456", "ya29.", "Bearer"} {
		assert.NotContains(t, logged.String(), secret)
	}
	assert.Contains(t, logged.String(), "level=WARN")
}

func TestKicker_logsSanitizedWarningOnTimeout(t *testing.T) {
	var logged strings.Builder
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"metadata-secret","expires_in":3600}`)
	}))
	defer metadata.Close()
	releaseTask := make(chan struct{})
	tasks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-releaseTask
	}))
	defer func() {
		close(releaseTask)
		tasks.Close()
	}()
	kicker, err := deliverykick.New(deliverykick.Config{
		Queue: "projects/p/locations/l/queues/q", TargetURL: "https://worker.example/jobs/auth_email_delivery",
		TasksBaseURL: tasks.URL + "/v2", MetadataBaseURL: metadata.URL, HTTPClient: tasks.Client(), Clock: clock.NewSystem(),
		Logger: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	kicker.Kick(ctx)

	assert.Contains(t, logged.String(), "level=WARN")
	assert.Contains(t, logged.String(), "cloud_tasks")
	for _, secret := range []string{"ana@example.mx", "deadbeef", "123456", "metadata-secret", "Bearer", "private response body"} {
		assert.NotContains(t, logged.String(), secret)
	}
}

func TestKicker_respectsCanceledContext(t *testing.T) {
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer metadata.Close()
	tasks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { t.Error("task request should not be sent") }))
	defer tasks.Close()
	kicker, err := deliverykick.New(deliverykick.Config{
		Queue: "projects/p/locations/l/queues/q", TargetURL: "https://worker.example/jobs/auth_email_delivery",
		TasksBaseURL: tasks.URL + "/v2", MetadataBaseURL: metadata.URL, HTTPClient: tasks.Client(), Clock: clock.NewSystem(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	kicker.Kick(ctx)
}
