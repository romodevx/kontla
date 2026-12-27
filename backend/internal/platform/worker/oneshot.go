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
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	if !strings.HasPrefix(r.URL.Path, jobsPrefix) {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, jobsPrefix)
	if name == "" || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	job, timeout, ok := h.registry.Lookup(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.run(w, r, job, timeout)
}

func (h *OneShotHandler) run(w http.ResponseWriter, r *http.Request, job Job, timeout time.Duration) {
	started := time.Now()
	unlock, locked, err := h.locker.TryLock(r.Context(), job.Name())
	if err != nil {
		h.logOutcome(r.Context(), job.Name(), time.Since(started), err, nil)
		h.writeResponse(w, http.StatusInternalServerError, job.Name(), "failed")
		return
	}
	if !locked {
		h.logger.InfoContext(r.Context(), "job skipped: lock held", slog.String("job", job.Name()), slog.Duration("duration", time.Since(started)))
		h.writeResponse(w, http.StatusOK, job.Name(), "skipped")
		return
	}
	if unlock != nil {
		defer unlock()
	}
	runCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	err = runRecovering(runCtx, job)
	took := time.Since(started)
	h.logOutcome(r.Context(), job.Name(), took, err, runCtx.Err())
	if err != nil {
		h.writeResponse(w, http.StatusInternalServerError, job.Name(), "failed")
		return
	}
	h.writeResponse(w, http.StatusOK, job.Name(), "ran")
}

func (h *OneShotHandler) logOutcome(ctx context.Context, name string, took time.Duration, err, ctxErr error) {
	attrs := []any{slog.String("job", name), slog.Duration("duration", took)}
	switch {
	case err == nil:
		h.logger.InfoContext(ctx, "job finished", attrs...)
	case errors.Is(err, ErrJobPanicked):
		h.logger.ErrorContext(ctx, "job panicked", append(attrs, slog.Any("error", err))...)
	case causedBy(err, ctxErr, context.DeadlineExceeded):
		h.logger.WarnContext(ctx, "job timed out", append(attrs, slog.Any("error", err))...)
	case causedBy(err, ctxErr, context.Canceled):
		h.logger.InfoContext(ctx, "job cancelled", append(attrs, slog.Any("error", err))...)
	default:
		h.logger.ErrorContext(ctx, "job failed", append(attrs, slog.Any("error", err))...)
	}
}

func (h *OneShotHandler) writeResponse(w http.ResponseWriter, status int, name, outcome string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(oneShotResponse{Job: name, Status: outcome})
}
