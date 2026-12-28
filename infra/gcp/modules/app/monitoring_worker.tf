# Alerts for worker scheduling and the on-demand auth delivery queue.
locals {
  worker_freshness_jobs = {
    auth_email_delivery = {
      window = "600s"
    }
    key_reseal = {
      window = "2700s"
    }
    records_purge = {
      window = "10800s"
    }
    # Cloud Monitoring caps an absence window at 23h30m, so this job runs twice a day
    # (main.tf) and the window tolerates one missed run.
    revenuecat_events_purge = {
      window = "84600s"
    }
    subscriptions_reconcile = {
      window = "1200s"
    }
    reminders = {
      window = "1200s"
    }
  }
}

resource "google_monitoring_alert_policy" "scheduler_failed_attempt" {
  for_each = google_cloud_scheduler_job.jobs
  project  = var.project_id

  display_name = "${var.name_prefix}: ${each.key} scheduler attempt failed"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = "Cloud Scheduler ERROR for ${each.key}"
    condition_matched_log {
      filter = "resource.type=\"cloud_scheduler_job\" AND resource.labels.job_id=\"${each.value.name}\" AND severity>=ERROR"
    }
  }

  alert_strategy {
    notification_rate_limit {
      period = "300s"
    }
    auto_close = "1800s"
  }

  documentation {
    content   = "Cloud Scheduler reported a failed attempt for ${each.key}. Check the scheduler and worker logs, then follow docs/runbooks/deploy-gcp.md, Worker alerts."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}

resource "google_logging_metric" "worker_freshness" {
  for_each = { for name, config in local.worker_freshness_jobs : name => config if contains(keys(google_cloud_scheduler_job.jobs), name) }
  project  = var.project_id
  name     = "${var.name_prefix}-worker-${each.key}-ran"

  filter = "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"${var.name_prefix}-worker\" AND jsonPayload.job=\"${each.key}\" AND jsonPayload.outcome=\"ran\""
  metric_descriptor {
    metric_kind = "DELTA"
    value_type  = "INT64"
  }
}

resource "google_monitoring_alert_policy" "scheduler_freshness" {
  for_each = google_logging_metric.worker_freshness
  project  = var.project_id

  display_name = "${var.name_prefix}: ${each.key} has no worker run"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = "No ${each.key} ran outcome within its freshness window"
    condition_absent {
      filter   = "resource.type=\"cloud_run_revision\" AND metric.type=\"logging.googleapis.com/user/${each.value.name}\""
      duration = local.worker_freshness_jobs[each.key].window
      # One series per revision: sum them so a deploy that retires a revision does not
      # read as an absent run.
      aggregations {
        alignment_period     = "300s"
        per_series_aligner   = "ALIGN_SUM"
        cross_series_reducer = "REDUCE_SUM"
      }
    }
  }

  alert_strategy {
    auto_close = "3600s"
  }

  documentation {
    content   = "No ${each.key} worker outcome=ran log was observed within its freshness window. A skipped scheduler request is not a successful job run. Check worker health and docs/runbooks/deploy-gcp.md, Worker alerts."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}

resource "google_monitoring_alert_policy" "auth_delivery_queue" {
  for_each = {
    depth = {
      metric     = "cloudtasks.googleapis.com/queue/depth"
      filter     = ""
      threshold  = 10
      comparison = "COMPARISON_GT"
      duration   = "600s"
      aligner    = "ALIGN_MAX"
      title      = "Auth delivery queue is backing up"
      doc        = "The auth_delivery queue has more than 10 pending tasks for ten minutes. Check Cloud Tasks dispatch and worker health."
    }
    failures = {
      metric     = "cloudtasks.googleapis.com/queue/task_attempt_count"
      filter     = " AND metric.labels.response_code!=\"OK\""
      threshold  = 0
      comparison = "COMPARISON_GT"
      duration   = "300s"
      aligner    = "ALIGN_SUM"
      title      = "Auth delivery task dispatch failed"
      doc        = "Cloud Tasks recorded failed auth_delivery dispatch attempts. Check worker IAM, ingress, and service logs."
    }
  }
  project      = var.project_id
  display_name = "${var.name_prefix}: ${each.value.title}"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = each.value.title
    condition_threshold {
      filter          = "metric.type=\"${each.value.metric}\" AND resource.type=\"cloud_tasks_queue\" AND resource.labels.project_id=\"${var.project_id}\" AND resource.labels.location=\"${var.jobs_location}\" AND resource.labels.queue_id=\"auth-delivery\"${each.value.filter}"
      comparison      = each.value.comparison
      threshold_value = each.value.threshold
      duration        = each.value.duration
      aggregations {
        alignment_period   = "300s"
        per_series_aligner = each.value.aligner
      }
    }
  }

  alert_strategy {
    auto_close = "1800s"
  }

  documentation {
    content   = "${each.value.doc} See docs/runbooks/deploy-gcp.md, Worker alerts."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}

resource "google_monitoring_alert_policy" "worker_admin_activity" {
  project      = var.project_id
  display_name = "${var.name_prefix}: worker scheduling or IAM changed"
  combiner     = "OR"
  severity     = "CRITICAL"

  conditions {
    display_name = "Scheduler, Cloud Tasks queue, or worker IAM admin activity"
    condition_matched_log {
      filter = <<-EOT
        log_id("cloudaudit.googleapis.com/activity") AND (
          (protoPayload.serviceName="cloudscheduler.googleapis.com" AND protoPayload.methodName=~"(PauseJob|DeleteJob|UpdateJob)$") OR
          (protoPayload.serviceName="cloudtasks.googleapis.com" AND protoPayload.methodName=~"(UpdateQueue|DeleteQueue|PauseQueue|ResumeQueue|PurgeQueue|SetIamPolicy)$" AND protoPayload.resourceName=~"auth-delivery") OR
          (protoPayload.serviceName="run.googleapis.com" AND protoPayload.methodName=~"SetIamPolicy$" AND protoPayload.resourceName=~"${var.name_prefix}-worker") OR
          (protoPayload.serviceName="iam.googleapis.com" AND protoPayload.methodName=~"SetIamPolicy$" AND protoPayload.resourceName=~"${var.name_prefix}-jobs-invoker")
        )
      EOT
    }
  }

  alert_strategy {
    notification_rate_limit {
      period = "300s"
    }
    auto_close = "1800s"
  }

  documentation {
    content   = "An administrator changed a worker scheduler job, the auth_delivery queue, or IAM on the worker service or jobs-invoker service account. Verify the actor and intended change in Cloud Audit Logs."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}
