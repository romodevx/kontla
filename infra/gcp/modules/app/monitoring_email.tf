# Resend health and auth-email delivery alerts. Provider logs are emitted only by the
# worker; dropped counts come from its "auth email delivery finished" summary.
resource "google_monitoring_alert_policy" "email_provider" {
  for_each = {
    auth_failed = {
      event                      = "email_provider_auth_failed"
      severity                   = "ERROR"
      title                      = "Resend authentication failed"
      doc                        = "The worker could not authenticate with Resend. Verify the restricted sending key and rotate it if suspected compromised."
      rate_limited_notifications = false
    }
    rate_limited = {
      event                      = "email_provider_rate_limited"
      severity                   = "WARNING"
      title                      = "Resend rate limited email delivery"
      doc                        = "Resend returned a rate limit response. Check worker retries and provider quota. Notifications are limited to one per hour."
      rate_limited_notifications = true
    }
  }
  project      = var.project_id
  display_name = "${var.name_prefix}: ${each.value.title}"
  combiner     = "OR"
  severity     = each.value.severity

  conditions {
    display_name = each.value.title
    condition_matched_log {
      filter = "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"${var.name_prefix}-worker\" AND jsonPayload.event=\"${each.value.event}\""
    }
  }

  alert_strategy {
    dynamic "notification_rate_limit" {
      for_each = each.value.rate_limited_notifications ? [1] : []
      content {
        period = "3600s"
      }
    }
    auto_close = "1800s"
  }

  documentation {
    content   = "${each.value.doc} See docs/runbooks/deploy-gcp.md, Email provider (Resend)."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}

resource "google_logging_metric" "email_dropped" {
  project = var.project_id
  name    = "${var.name_prefix}-worker-auth-email-dropped"

  filter = "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"${var.name_prefix}-worker\" AND jsonPayload.event=\"auth email delivery finished\" AND jsonPayload.dropped>0"

  metric_descriptor {
    metric_kind = "DELTA"
    value_type  = "INT64"
  }
}

resource "google_monitoring_alert_policy" "email_dropped" {
  project      = var.project_id
  display_name = "${var.name_prefix}: auth email delivery dropped messages"
  combiner     = "OR"
  severity     = "ERROR"

  conditions {
    display_name = "A worker delivery summary reports dropped auth email"
    condition_threshold {
      filter          = "resource.type=\"cloud_run_revision\" AND metric.type=\"logging.googleapis.com/user/${google_logging_metric.email_dropped.name}\""
      comparison      = "COMPARISON_GT"
      threshold_value = 0
      duration        = "0s"

      aggregations {
        alignment_period   = "900s"
        per_series_aligner = "ALIGN_SUM"
      }
    }
  }

  alert_strategy {
    auto_close = "3600s"
  }

  documentation {
    content   = "The worker delivery summary reported dropped auth email. Inspect worker logs without exposing addresses or codes, then follow docs/runbooks/deploy-gcp.md, Email provider (Resend)."
    mime_type = "text/markdown"
  }

  notification_channels = var.alert_notification_channels
}
