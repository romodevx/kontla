mock_provider "google" {}

variables {
  project_id        = "test-project"
  region            = "northamerica-south1"
  name_prefix       = "kt-test"
  app_env           = "staging"
  create_workloads  = true
  network_name      = "net"
  subnet_name       = "subnet"
  db_server_ca_cert = "public-ca-placeholder"
  email_from        = "Kontla <no-reply@kontla.com>"
  email_domain      = "kontla.com"
}

run "resend_is_worker_only_and_least_privilege" {
  command = plan

  assert {
    condition     = google_secret_manager_secret.this["resend-api-key"].secret_id == "kt-test-resend-api-key"
    error_message = "The per-environment Resend API key secret must exist."
  }

  assert {
    condition     = contains(keys(google_secret_manager_secret_iam_member.accessor), "resend-api-key/worker")
    error_message = "The worker service account must have access to the Resend key."
  }

  assert {
    condition     = length([for k in keys(google_secret_manager_secret_iam_member.accessor) : k if startswith(k, "resend-api-key/") && k != "resend-api-key/worker"]) == 0
    error_message = "Only the worker service account may access the Resend key."
  }

  assert {
    condition     = alltrue([for binding in google_project_iam_member.worker_fcm : binding.role != "roles/secretmanager.secretAccessor"])
    error_message = "The Resend key must not be granted through project-level IAM."
  }

  assert {
    condition     = contains(output.secret_ids, "kt-test-resend-api-key")
    error_message = "The Resend key must gate workload creation until it has a version."
  }

  assert {
    condition = { for e in google_cloud_run_v2_service.worker[0].template[0].containers[0].env : e.name => e.value if contains(["EMAIL_PROVIDER", "EMAIL_FROM", "EMAIL_DOMAIN"], e.name) } == {
      EMAIL_PROVIDER = "resend"
      EMAIL_FROM     = "Kontla <no-reply@kontla.com>"
      EMAIL_DOMAIN   = "kontla.com"
    }
    error_message = "The worker must receive the Resend provider and sender settings as plain env vars."
  }

  assert {
    condition     = one([for e in google_cloud_run_v2_service.worker[0].template[0].containers[0].env : e.value_source[0].secret_key_ref[0].secret if e.name == "RESEND_API_KEY"]) == "kt-test-resend-api-key"
    error_message = "The worker must read RESEND_API_KEY from Secret Manager."
  }

  assert {
    condition     = length([for e in google_cloud_run_v2_service.api[0].template[0].containers[0].env : e.name if e.name == "RESEND_API_KEY" || startswith(e.name, "EMAIL_")]) == 0
    error_message = "The API must not receive Resend configuration or credentials."
  }
}

run "email_alerts_are_scoped_to_cloud_run" {
  command = plan

  assert {
    condition     = toset(keys(google_monitoring_alert_policy.email_provider)) == toset(["auth_failed", "rate_limited"])
    error_message = "Resend auth failures and rate limits must each have a log-match alert."
  }

  assert {
    condition = alltrue([
      for policy in values(google_monitoring_alert_policy.email_provider) :
      strcontains(policy.conditions[0].condition_matched_log[0].filter, "resource.type=\"cloud_run_revision\"") &&
      strcontains(policy.conditions[0].condition_matched_log[0].filter, "resource.labels.service_name=\"kt-test-worker\"")
    ])
    error_message = "Email provider log alerts must be restricted to the worker Cloud Run service."
  }

  assert {
    condition = alltrue([
      for event, policy in google_monitoring_alert_policy.email_provider :
      strcontains(policy.conditions[0].condition_matched_log[0].filter, "jsonPayload.event=\"email_provider_${event}\"") &&
      toset(policy.notification_channels) == toset(var.alert_notification_channels)
    ])
    error_message = "Each provider alert must match its event and use the configured notification channels."
  }

  assert {
    condition     = strcontains(google_monitoring_alert_policy.email_provider["rate_limited"].alert_strategy[0].notification_rate_limit[0].period, "3600s")
    error_message = "Rate-limit notifications must be limited to one per hour."
  }

  assert {
    condition     = alltrue([for name, policy in google_monitoring_alert_policy.email_provider : length(policy.alert_strategy[0].notification_rate_limit) == 1]) && google_monitoring_alert_policy.email_provider["auth_failed"].alert_strategy[0].notification_rate_limit[0].period == "300s"
    error_message = "Cloud Monitoring requires notification_rate_limit on log-match policies; auth failures notify at most every 5 minutes."
  }

  assert {
    condition     = strcontains(google_logging_metric.email_dropped.filter, "resource.type=\"cloud_run_revision\"") && strcontains(google_logging_metric.email_dropped.filter, "jsonPayload.dropped>0")
    error_message = "Dropped auth email logs must be counted by a worker-scoped log-based metric."
  }

  assert {
    condition     = strcontains(google_monitoring_alert_policy.email_dropped.conditions[0].condition_threshold[0].filter, "resource.type=\"cloud_run_revision\"")
    error_message = "The dropped-email threshold alert must be restricted to Cloud Run revisions."
  }
}

run "email_from_required_when_workloads_are_created" {
  command = plan

  variables {
    email_from = "  "
  }

  expect_failures = [var.email_from]
}

run "email_domain_required_when_workloads_are_created" {
  command = plan

  variables {
    email_domain = "  "
  }

  expect_failures = [var.email_domain]
}

run "dropped_metric_matches_the_delivery_summary_log" {
  command = plan

  assert {
    condition     = strcontains(google_logging_metric.email_dropped.filter, "jsonPayload.msg=\"auth email delivery finished\"") && !strcontains(google_logging_metric.email_dropped.filter, "jsonPayload.event=")
    error_message = "The delivery summary log carries its text in msg (slog), not event."
  }
}
