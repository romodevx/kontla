package config

import "fmt"

// WorkerMode selects scheduled polling or one-job-per-request execution.
type WorkerMode string

const (
	// WorkerModePoll runs the scheduled in-process worker.
	WorkerModePoll WorkerMode = "poll"
	// WorkerModeHTTP runs one registered job for each HTTP request.
	WorkerModeHTTP WorkerMode = "http"
)

func parseWorkerMode(lookup Lookup) (WorkerMode, error) {
	value, ok := lookup("WORKER_MODE")
	if !ok || value == "" {
		return WorkerModePoll, nil
	}
	mode := WorkerMode(value)
	if mode != WorkerModePoll && mode != WorkerModeHTTP {
		return "", fmt.Errorf("WORKER_MODE %q must be poll or http", value)
	}
	return mode, nil
}
