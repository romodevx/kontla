# Plan-only contract for the on-demand HTTP worker and its authenticated triggers.
mock_provider "google" {}

override_resource {
  target          = google_cloud_run_v2_service.worker[0]
  override_during = plan
  values = {
    uri = "https://kt-test-worker-abc.a.run.app"
  }
}

override_resource {
  target          = google_service_account.jobs_invoker[0]
  override_during = plan
  values = {
    email = "kt-test-jobs-invoker@test-project.iam.gserviceaccount.com"
  }
}

variables {
  project_id        = "test-project"
  region            = "northamerica-south1"
  jobs_location     = "us-south1"
  name_prefix       = "kt-test"
  app_env           = "staging"
  create_workloads  = true
  network_name      = "net"
  subnet_name       = "subnet"
  db_server_ca_cert = "public-ca-placeholder"
}

run "worker_jobs_and_api_wiring" {
  command = plan

  assert {
    condition     = google_cloud_run_v2_service.worker[0].ingress == "INGRESS_TRAFFIC_INTERNAL_ONLY" && google_cloud_run_v2_service.worker[0].template[0].containers[0].ports[0].container_port == 8080 && google_cloud_run_v2_service.worker[0].template[0].timeout == "690s" && google_cloud_run_v2_service.worker[0].template[0].max_instance_request_concurrency == 4 && google_cloud_run_v2_service.worker[0].template[0].containers[0].resources[0].cpu_idle
    error_message = "The worker is an HTTP Cloud Run service."
  }
  assert {
    condition     = contains([for e in google_cloud_run_v2_service.worker[0].template[0].containers[0].env : e.name], "WORKER_MODE") && [for e in google_cloud_run_v2_service.worker[0].template[0].containers[0].env : e.value if e.name == "WORKER_MODE"][0] == "http" && google_cloud_run_v2_service.worker[0].template[0].scaling[0].min_instance_count == 0
    error_message = "Worker uses HTTP mode and scales to zero."
  }
  assert {
    condition     = length([for binding in google_cloud_run_v2_service_iam_member.worker_invoker : binding.member if binding.member == "allUsers"]) == 0
    error_message = "The worker has no public invoker binding."
  }
  assert {
    condition     = google_cloud_run_v2_service_iam_member.worker_invoker[0].role == "roles/run.invoker" && google_service_account.jobs_invoker[0].account_id == "kt-test-jobs-invoker"
    error_message = "Only the jobs invoker service account receives worker invoker."
  }
  assert {
    condition     = google_cloud_tasks_queue.auth_delivery[0].location == "us-south1" && google_cloud_tasks_queue.auth_delivery[0].rate_limits[0].max_dispatches_per_second == 1 && google_cloud_tasks_queue.auth_delivery[0].rate_limits[0].max_concurrent_dispatches == 1 && google_cloud_tasks_queue.auth_delivery[0].retry_config[0].max_attempts == 3 && google_cloud_tasks_queue.auth_delivery[0].retry_config[0].min_backoff == "10s" && google_cloud_tasks_queue.auth_delivery[0].retry_config[0].max_backoff == "60s" && google_cloud_tasks_queue.auth_delivery[0].retry_config[0].max_retry_duration == "120s" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].uri_override[0].uri_override_enforce_mode == "ALWAYS" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].uri_override[0].host == "kt-test-worker-abc.a.run.app" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].uri_override[0].path_override[0].path == "/jobs/auth_email_delivery" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].uri_override[0].scheme == "HTTPS" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].http_method == "POST" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].oidc_token[0].service_account_email == "kt-test-jobs-invoker@test-project.iam.gserviceaccount.com" && google_cloud_tasks_queue.auth_delivery[0].http_target[0].oidc_token[0].audience == "https://kt-test-worker-abc.a.run.app"
    error_message = "Auth delivery queue has the required region and dispatch/retry limits."
  }
  assert {
    condition     = contains(keys(google_cloud_scheduler_job.jobs), "auth_email_delivery") && contains(keys(google_cloud_scheduler_job.jobs), "reminders") && contains(keys(google_cloud_scheduler_job.jobs), "key_reseal") && contains(keys(google_cloud_scheduler_job.jobs), "records_purge") && contains(keys(google_cloud_scheduler_job.jobs), "revenuecat_events_purge") && !contains(keys(google_cloud_scheduler_job.jobs), "subscriptions_reconcile")
    error_message = "All base jobs are scheduled and subscriptions reconciliation is absent when disabled."
  }
  assert {
    condition     = google_cloud_scheduler_job.jobs["auth_email_delivery"].schedule == "* * * * *" && google_cloud_scheduler_job.jobs["reminders"].schedule == "*/5 * * * *" && google_cloud_scheduler_job.jobs["key_reseal"].schedule == "*/15 * * * *" && google_cloud_scheduler_job.jobs["records_purge"].schedule == "0 * * * *" && google_cloud_scheduler_job.jobs["revenuecat_events_purge"].schedule == "30 3,15 * * *" && google_cloud_scheduler_job.jobs["auth_email_delivery"].time_zone == "America/Mexico_City"
    error_message = "Scheduler jobs use the requested cron schedules and Mexico City time zone."
  }
  assert {
    condition     = toset([for e in google_cloud_run_v2_service.api[0].template[0].containers[0].env : e.name if contains(["AUTH_DELIVERY_TASKS_QUEUE", "AUTH_DELIVERY_TASKS_URL", "AUTH_DELIVERY_TASKS_INVOKER", "AUTH_DELIVERY_TASKS_AUDIENCE"], e.name)]) == toset(["AUTH_DELIVERY_TASKS_QUEUE", "AUTH_DELIVERY_TASKS_URL"])
    error_message = "API receives queue and task URL only; queue-level auth is Terraform-owned."
  }
  assert {
    condition     = google_cloud_tasks_queue_iam_member.api_enqueuer[0].role == "roles/cloudtasks.enqueuer" && google_cloud_tasks_queue_iam_member.api_enqueuer[0].location == "us-south1"
    error_message = "API has only the queue-scoped Cloud Tasks enqueuer role."
  }
  assert {
    condition     = google_cloud_scheduler_job.jobs["records_purge"].attempt_deadline == "630s" && google_cloud_scheduler_job.jobs["key_reseal"].attempt_deadline == "630s" && google_cloud_scheduler_job.jobs["reminders"].attempt_deadline == "270s" && google_cloud_scheduler_job.jobs["auth_email_delivery"].attempt_deadline == "60s"
    error_message = "Scheduler deadlines include the per-job timeout plus margin, with a 60 second auth delivery allowance."
  }
  assert {
    condition     = length(google_monitoring_alert_policy.scheduler_failed_attempt) == length(google_cloud_scheduler_job.jobs)
    error_message = "Every scheduler job has a failed-attempt alert."
  }
  assert {
    condition     = toset(keys(google_logging_metric.worker_freshness)) == toset(["auth_email_delivery", "key_reseal", "records_purge", "revenuecat_events_purge", "reminders"]) && alltrue([for name, metric in google_logging_metric.worker_freshness : strcontains(metric.filter, "jsonPayload.job=\"${name}\"") && strcontains(metric.filter, "jsonPayload.outcome=\"ran\"")])
    error_message = "Every enabled base job has a freshness metric sourced from its worker ran outcome."
  }
  assert {
    condition     = google_monitoring_alert_policy.scheduler_freshness["auth_email_delivery"].conditions[0].condition_absent[0].duration == "600s" && google_monitoring_alert_policy.scheduler_freshness["key_reseal"].conditions[0].condition_absent[0].duration == "2700s" && google_monitoring_alert_policy.scheduler_freshness["records_purge"].conditions[0].condition_absent[0].duration == "10800s" && google_monitoring_alert_policy.scheduler_freshness["revenuecat_events_purge"].conditions[0].condition_absent[0].duration == "84600s" && google_monitoring_alert_policy.scheduler_freshness["reminders"].conditions[0].condition_absent[0].duration == "1200s"
    error_message = "Worker freshness alerts use the requested absence windows."
  }
  assert {
    condition     = alltrue([for name, policy in google_monitoring_alert_policy.scheduler_freshness : strcontains(policy.conditions[0].condition_absent[0].filter, "resource.type=\"cloud_run_revision\"") && policy.conditions[0].condition_absent[0].aggregations[0].cross_series_reducer == "REDUCE_SUM" && policy.conditions[0].condition_absent[0].aggregations[0].per_series_aligner == "ALIGN_SUM" && tonumber(trimsuffix(policy.conditions[0].condition_absent[0].duration, "s")) <= 84600])
    error_message = "Freshness alerts restrict resource.type (API requirement), sum across revisions so a deploy does not fire them, and stay within the 23h30m absence limit."
  }
  assert {
    condition     = strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "UpdateQueue") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "DeleteQueue") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "PauseQueue") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "ResumeQueue") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "PurgeQueue") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "SetIamPolicy") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "cloudscheduler.googleapis.com") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "run.googleapis.com") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "jobs-invoker") && strcontains(google_monitoring_alert_policy.worker_admin_activity.conditions[0].condition_matched_log[0].filter, "auth-delivery")
    error_message = "Worker admin activity includes Cloud Tasks queue changes and IAM policy changes."
  }
  assert {
    condition     = length(google_monitoring_alert_policy.auth_delivery_queue) == 2 && google_monitoring_alert_policy.worker_admin_activity.display_name != ""
    error_message = "Queue depth, dispatch failures, and worker admin activity are alerted."
  }
}

run "subscriptions_scheduler_is_enabled_with_the_module" {
  command = plan
  variables {
    subscriptions_enabled = true
    subscriptions_settings = {
      project_id            = "rc-project"
      accepted_environments = ["SANDBOX"]
      product_periods       = { kt_pro_monthly = "monthly" }
    }
  }
  assert {
    condition     = contains(keys(google_cloud_scheduler_job.jobs), "subscriptions_reconcile")
    error_message = "Subscriptions reconciliation is scheduled only when subscriptions are enabled."
  }
  assert {
    condition     = contains(keys(google_logging_metric.worker_freshness), "subscriptions_reconcile") && strcontains(google_logging_metric.worker_freshness["subscriptions_reconcile"].filter, "jsonPayload.job=\"subscriptions_reconcile\"") && google_monitoring_alert_policy.scheduler_freshness["subscriptions_reconcile"].conditions[0].condition_absent[0].duration == "1200s"
    error_message = "Subscriptions reconciliation has a freshness alert when enabled."
  }
}
