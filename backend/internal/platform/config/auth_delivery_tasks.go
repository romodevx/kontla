package config

import (
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
)

const (
	keyAuthDeliveryTasksQueue    = "AUTH_DELIVERY_TASKS_QUEUE"
	keyAuthDeliveryTasksURL      = "AUTH_DELIVERY_TASKS_URL"
	keyAuthDeliveryTasksInvoker  = "AUTH_DELIVERY_TASKS_INVOKER"
	keyAuthDeliveryTasksAudience = "AUTH_DELIVERY_TASKS_AUDIENCE"
)

var authDeliveryTasksQueuePattern = regexp.MustCompile(`^projects/[A-Za-z0-9:._-]+/locations/[a-z0-9-]+/queues/[A-Za-z0-9_-]+$`)

// AuthDeliveryTasks configures the API's Cloud Tasks kick of the private
// auth email worker. Noop is only valid in local development.
type AuthDeliveryTasks struct {
	Queue    string
	URL      string
	Invoker  string
	Audience string
	Noop     bool
}

// LoadAuthDeliveryTasks validates the Cloud Tasks settings used by cmd/api.
// All four settings are required outside dev; none means local worker polling.
func LoadAuthDeliveryTasks(lookup Lookup) (AuthDeliveryTasks, error) {
	env, err := parseEnvironment(lookup)
	if err != nil {
		return AuthDeliveryTasks{}, err
	}
	keys := []string{keyAuthDeliveryTasksQueue, keyAuthDeliveryTasksURL, keyAuthDeliveryTasksInvoker, keyAuthDeliveryTasksAudience}
	values := make([]string, len(keys))
	set := 0
	for i, key := range keys {
		values[i] = strings.TrimSpace(valueOr(lookup, key, ""))
		if values[i] != "" {
			set++
		}
	}
	if set == 0 && env == EnvDev {
		return AuthDeliveryTasks{Noop: true}, nil
	}
	if set != len(keys) {
		if set == 0 {
			return AuthDeliveryTasks{}, fmt.Errorf("%s is required outside dev", keyAuthDeliveryTasksQueue)
		}
		return AuthDeliveryTasks{}, fmt.Errorf("%s settings must all be set or all be unset", strings.Join(keys, ", "))
	}
	if !authDeliveryTasksQueuePattern.MatchString(values[0]) {
		return AuthDeliveryTasks{}, fmt.Errorf("%s is not a projects/<project>/locations/<location>/queues/<queue> resource name", keys[0])
	}
	if err := validateHTTPSURL(keys[1], values[1]); err != nil {
		return AuthDeliveryTasks{}, err
	}
	address, err := mail.ParseAddress(values[2])
	if err != nil || address.Address != values[2] || !strings.HasSuffix(address.Address, ".iam.gserviceaccount.com") {
		return AuthDeliveryTasks{}, fmt.Errorf("%s must be a service account email", keys[2])
	}
	if err := validateHTTPSURL(keys[3], values[3]); err != nil {
		return AuthDeliveryTasks{}, err
	}
	return AuthDeliveryTasks{Queue: values[0], URL: values[1], Invoker: values[2], Audience: values[3]}, nil
}

func validateHTTPSURL(key, raw string) error {
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s must be an HTTPS URL", key)
	}
	return nil
}
