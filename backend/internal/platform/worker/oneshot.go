package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	healthPath = "/healthz"
	jobsPrefix = "/jobs/"

	outcomeRan     = "ran"
	outcomeFailed  = "failed"
	outcomeSkipped = "skipped"

	triggerTask      = "task"
	triggerScheduler = "scheduler"
	triggerUnknown   = "unknown"
)

// Locker takes a per-job lock and returns an unlock function for the same
// session. A false result means another request currently owns the lock.
type Locker interface {
	TryLock(ctx context.Context, name string) (unlock func(), ok bool, err error)
}

// OneShotHandler runs exactly one registered job for each POST /jobs/{name}.
type OneShotHandler struct {
	registry *Registry
	locker   Locker
	logger   *slog.Logger
}

type oneShotResponse struct {
	Job    string `json:"job"`
	Status string `json:"status"`
}

type outcomeLog struct {
	jobName    string
	duration   time.Duration
	err        error
	contextErr error
	trigger    string
}

// NewOneShotHandler creates the HTTP handler for a frozen job registry.
func NewOneShotHandler(registry *Registry, locker Locker, logger *slog.Logger) (*OneShotHandler, error) {
	if registry == nil || locker == nil {
		return nil, errors.New("worker: one-shot handler needs a registry and locker")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &OneShotHandler{registry: registry, locker: locker, logger: logger}, nil
}

func (h *OneShotHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == healthPath {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	name, ok := parseJobName(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	job, timeout, ok := h.registry.Lookup(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
		http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.NoBody
	h.run(w, r, job, timeout)
}

func parseJobName(path string) (string, bool) {
	if !strings.HasPrefix(path, jobsPrefix) {
		return "", false
	}
	name := strings.TrimPrefix(path, jobsPrefix)
	return name, name != "" && !strings.Contains(name, "/")
}

func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}

func (h *OneShotHandler) run(w http.ResponseWriter, r *http.Request, job Job, timeout time.Duration) {
	started := time.Now()
	trigger := requestTrigger(r)
	unlock, locked, err := h.locker.TryLock(r.Context(), job.Name())
	if err != nil {
		h.logOutcome(r.Context(), outcomeLog{jobName: job.Name(), duration: time.Since(started), err: err, trigger: trigger})
		h.writeResponse(w, http.StatusInternalServerError, job.Name(), outcomeFailed)
		return
	}
	if !locked {
		h.logger.InfoContext(r.Context(), "job skipped: lock held",
			slog.String("job", job.Name()),
			slog.String("outcome", outcomeSkipped),
			slog.Int64("duration_ms", time.Since(started).Milliseconds()),
			slog.String("trigger", trigger),
		)
		h.writeResponse(w, http.StatusOK, job.Name(), outcomeSkipped)
		return
	}
	if unlock != nil {
		defer unlock()
	}
	runCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	err = runRecovering(runCtx, job)
	took := time.Since(started)
	h.logOutcome(r.Context(), outcomeLog{jobName: job.Name(), duration: took, err: err, contextErr: runCtx.Err(), trigger: trigger})
	if err != nil {
		h.writeResponse(w, http.StatusInternalServerError, job.Name(), outcomeFailed)
		return
	}
	h.writeResponse(w, http.StatusOK, job.Name(), outcomeRan)
}

func (h *OneShotHandler) logOutcome(ctx context.Context, details outcomeLog) {
	outcome := outcomeRan
	if details.err != nil {
		outcome = outcomeFailed
	}
	attrs := []any{
		slog.String("job", details.jobName),
		slog.String("outcome", outcome),
		slog.Int64("duration_ms", details.duration.Milliseconds()),
		slog.String("trigger", details.trigger),
	}
	switch {
	case details.err == nil:
		h.logger.InfoContext(ctx, "job finished", attrs...)
	case errors.Is(details.err, ErrJobPanicked):
		h.logger.ErrorContext(ctx, "job panicked", append(attrs, slog.Any("error", details.err))...)
	case causedBy(details.err, details.contextErr, context.DeadlineExceeded):
		h.logger.WarnContext(ctx, "job timed out", append(attrs, slog.Any("error", details.err))...)
	case causedBy(details.err, details.contextErr, context.Canceled):
		h.logger.InfoContext(ctx, "job cancelled", append(attrs, slog.Any("error", details.err))...)
	default:
		h.logger.ErrorContext(ctx, "job failed", append(attrs, slog.Any("error", details.err))...)
	}
}

func requestTrigger(r *http.Request) string {
	if r.Header.Get("X-CloudTasks-QueueName") != "" || r.Header.Get("X-CloudTasks-TaskName") != "" {
		return triggerTask
	}
	if r.Header.Get("X-CloudScheduler-JobName") != "" {
		return triggerScheduler
	}
	return triggerUnknown
}

func (h *OneShotHandler) writeResponse(w http.ResponseWriter, status int, name, outcome string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(oneShotResponse{Job: name, Status: outcome})
}
