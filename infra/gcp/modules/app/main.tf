# The three workloads of the backend (ADR-0001) on Cloud Run:
#   api     Cloud Run service, public HTTPS, logs in to PostgreSQL as kt_app
#   worker  Private Cloud Run HTTP service for authenticated job requests, logs in as kt_worker
#   migrate Cloud Run job running `migrate up` as kt_owner, executed by CD before deploys
#
# create_workloads = false on the first apply: Cloud Run refuses a revision whose secret
# has no version yet, so the secrets are valued (runbook §4) before the workloads exist.
#
# Terraform owns the shape (identity, sizing, env, secrets, network); CD owns the image.
# The image is ignored after creation so a `terraform apply` never rolls a deploy back.

locals {
  workloads = {
    api     = "API service (kt_app)"
    worker  = "Worker service (kt_worker)"
    migrate = "Migration job (kt_owner)"
  }

  # Non-secret settings shared by the API and the worker.
  common_env = merge({
    APP_ENV   = var.app_env
    LOG_LEVEL = var.log_level
  }, var.key_ids)

  api_env = merge(local.common_env, {
    TRUSTED_PROXY_HOPS = tostring(var.trusted_proxy_hops)
    RATE_LIMIT_RPS     = tostring(var.rate_limit_rps)
    RATE_LIMIT_BURST   = tostring(var.rate_limit_burst)
    REQUEST_TIMEOUT    = var.request_timeout
    GOMEMLIMIT         = var.api_gomemlimit
    }, local.ai_env, local.subscriptions_env, var.create_workloads ? {
    AUTH_DELIVERY_TASKS_QUEUE = "projects/${var.project_id}/locations/${var.jobs_location}/queues/${google_cloud_tasks_queue.auth_delivery[0].name}"
    AUTH_DELIVERY_TASKS_URL   = "${google_cloud_run_v2_service.worker[0].uri}/jobs/auth_email_delivery"
  } : {})

  # module_aiassist settings (backend/internal/platform/config/ai.go). Only on the API and
  # only when ai_enabled: with AI off the binary keeps its built-in defaults. Settings not
  # listed here (timeouts, retries, monthly scan/advice limits, decode concurrency) keep
  # the backend defaults. AI_PROVIDER_REQUIRED declares the intent, so a revision that
  # starts without ANTHROPIC_API_KEY logs ai_provider_key_missing at ERROR (alerted) even
  # before module_aiassist is turned on for anyone. The worker never calls the provider.
  ai_env = var.ai_enabled ? merge({
    AI_PROVIDER_REQUIRED               = "true"
    AI_EXTRACT_MODEL                   = var.ai_settings.extract_model
    AI_ESCALATION_MODEL                = var.ai_settings.escalation_model
    AI_PER_MINUTE_CALL_LIMIT           = tostring(var.ai_settings.per_minute_call_limit)
    AI_TRIAL_DAILY_CALL_LIMIT          = tostring(var.ai_settings.trial_daily_call_limit)
    AI_PAID_DAILY_CALL_LIMIT           = tostring(var.ai_settings.paid_daily_call_limit)
    AI_USER_DAILY_COST_CAP_MICRO_USD   = tostring(var.ai_settings.user_daily_cost_cap_micro_usd)
    AI_GLOBAL_DAILY_COST_CAP_MICRO_USD = tostring(var.ai_settings.global_daily_cost_cap_micro_usd)
    AI_CIRCUIT_FAILURE_THRESHOLD       = tostring(var.ai_settings.circuit_failure_threshold)
    AI_CIRCUIT_COOLDOWN                = var.ai_settings.circuit_cooldown
  }, var.ai_settings.prices == null ? {} : { AI_PRICES = jsonencode(var.ai_settings.prices) }) : {}

  # M7 config is omitted entirely while the subscriptions module is disabled so both
  # binaries boot without references to not-yet-valued Secret Manager versions.
  subscriptions_env = var.subscriptions_enabled ? {
    REVENUECAT_MODE                  = var.subscriptions_settings.mode
    REVENUECAT_PROJECT_ID            = var.subscriptions_settings.project_id
    REVENUECAT_ACCEPTED_ENVIRONMENTS = join(",", var.subscriptions_settings.accepted_environments)
    REVENUECAT_PRODUCT_PERIODS       = join(",", [for product in sort(keys(var.subscriptions_settings.product_periods)) : "${product}=${var.subscriptions_settings.product_periods[product]}"])
    REVENUECAT_ENTITLEMENT_ID        = var.subscriptions_settings.entitlement_id
    REVENUECAT_SANDBOX_ALLOWED_USERS = join(",", var.subscriptions_settings.sandbox_allowed_users)
  } : {}

  worker_env = merge(local.common_env, {
    GOMEMLIMIT     = var.worker_gomemlimit
    EMAIL_PROVIDER = "resend"
    EMAIL_FROM     = var.email_from
    EMAIL_DOMAIN   = var.email_domain
  }, var.fcm_project_id == "" ? {} : { FCM_PROJECT_ID = var.fcm_project_id }, local.subscriptions_env)

  placeholder_image = "us-docker.pkg.dev/cloudrun/container/hello"

  db_ca_volume = "db-ca"
  db_ca_dir    = "/secrets/db-ca"
  db_ca_file   = "server-ca.pem"
}

resource "google_service_account" "runtime" {
  for_each     = local.workloads
  project      = var.project_id
  account_id   = "${var.name_prefix}-${each.key}"
  display_name = each.value
}

# --- api -------------------------------------------------------------------------------

resource "google_cloud_run_v2_service" "api" {
  count               = var.create_workloads ? 1 : 0
  project             = var.project_id
  name                = "${var.name_prefix}-api"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_ALL"
  deletion_protection = var.deletion_protection
  labels              = var.labels

  template {
    service_account                  = google_service_account.runtime["api"].email
    timeout                          = var.api_timeout
    max_instance_request_concurrency = var.api_concurrency
    execution_environment            = "EXECUTION_ENVIRONMENT_GEN2"

    scaling {
      min_instance_count = var.api_min_instances
      max_instance_count = var.api_max_instances
    }

    vpc_access {
      egress = "PRIVATE_RANGES_ONLY"
      network_interfaces {
        network    = var.network_name
        subnetwork = var.subnet_name
      }
    }

    volumes {
      name = local.db_ca_volume
      secret {
        secret = google_secret_manager_secret.db_ca.secret_id
        items {
          version = "latest"
          path    = local.db_ca_file
        }
      }
    }

    containers {
      name  = "api"
      image = local.placeholder_image

      volume_mounts {
        name       = local.db_ca_volume
        mount_path = local.db_ca_dir
      }

      ports {
        container_port = 8080
      }

      resources {
        limits = {
          cpu    = var.api_cpu
          memory = var.api_memory
        }
        cpu_idle          = true # request-based billing
        startup_cpu_boost = true
      }

      dynamic "env" {
        for_each = local.api_env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "env" {
        for_each = local.secret_env["api"]
        content {
          name = env.key
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.this[env.value].secret_id
              version = "latest"
            }
          }
        }
      }

      startup_probe {
        http_get {
          path = "/healthz"
          port = 8080
        }
        initial_delay_seconds = 0
        period_seconds        = var.api_startup_probe.period_seconds
        timeout_seconds       = var.api_startup_probe.timeout_seconds
        failure_threshold     = var.api_startup_probe.failure_threshold
      }

      liveness_probe {
        http_get {
          path = "/healthz"
          port = 8080
        }
        period_seconds    = var.api_liveness_probe.period_seconds
        timeout_seconds   = var.api_liveness_probe.timeout_seconds
        failure_threshold = var.api_liveness_probe.failure_threshold
      }
    }
  }

  lifecycle {
    ignore_changes = [
      template[0].containers[0].image,
      template[0].revision,
      template[0].labels,
      client,
      client_version,
      traffic,
    ]
  }

  depends_on = [
    google_secret_manager_secret_iam_member.accessor,
    google_secret_manager_secret_iam_member.db_ca,
    google_secret_manager_secret_version.db_ca,
  ]
}

# Public API: the mobile app calls it directly; authorization is the app's own JWT
# (ADR-0001), with RLS below it.
resource "google_cloud_run_v2_service_iam_member" "api_public" {
  count    = var.create_workloads ? 1 : 0
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_service.api[0].name
  role     = "roles/run.invoker"
  member   = "allUsers"
}

# --- worker ----------------------------------------------------------------------------

resource "google_cloud_run_v2_service" "worker" {
  count               = var.create_workloads ? 1 : 0
  project             = var.project_id
  name                = "${var.name_prefix}-worker"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_INTERNAL_ONLY"
  deletion_protection = var.deletion_protection
  labels              = var.labels

  template {
    service_account                  = google_service_account.runtime["worker"].email
    timeout                          = "690s"
    max_instance_request_concurrency = 4

    scaling {
      min_instance_count = 0
      max_instance_count = var.worker_max_instances
    }

    vpc_access {
      egress = "PRIVATE_RANGES_ONLY"
      network_interfaces {
        network    = var.network_name
        subnetwork = var.subnet_name
      }
    }

    volumes {
      name = local.db_ca_volume
      secret {
        secret = google_secret_manager_secret.db_ca.secret_id
        items {
          version = "latest"
          path    = local.db_ca_file
        }
      }
    }

    containers {
      name  = "worker"
      image = local.placeholder_image

      volume_mounts {
        name       = local.db_ca_volume
        mount_path = local.db_ca_dir
      }

      ports {
        container_port = 8080
      }

      resources {
        limits = {
          cpu    = var.worker_cpu
          memory = var.worker_memory
        }
        cpu_idle = true # request-based billing; the worker costs nothing while idle
      }

      env {
        name  = "WORKER_MODE"
        value = "http"
      }

      startup_probe {
        http_get {
          path = "/healthz"
          port = 8080
        }
        initial_delay_seconds = 0
        period_seconds        = 2
        timeout_seconds       = 2
        failure_threshold     = 15
      }

      dynamic "env" {
        for_each = local.worker_env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "env" {
        for_each = local.secret_env["worker"]
        content {
          name = env.key
          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.this[env.value].secret_id
              version = "latest"
            }
          }
        }
      }
    }
  }

  # CD owns the image; a Terraform apply must not roll a deploy back.
  lifecycle {
    ignore_changes = [
      template[0].containers[0].image,
      template[0].revision,
      template[0].labels,
      client,
      client_version,
    ]
  }

  depends_on = [
    google_secret_manager_secret_iam_member.accessor,
    google_secret_manager_secret_iam_member.db_ca,
    google_secret_manager_secret_version.db_ca,
  ]
}

# Cloud Tasks and Scheduler are unavailable in northamerica-south1. These jobs carry no
# payload or personal data; task bodies contain only the fixed job trigger.
resource "google_service_account" "jobs_invoker" {
  count        = var.create_workloads ? 1 : 0
  project      = var.project_id
  account_id   = "${var.name_prefix}-jobs-invoker"
  display_name = "Authenticated worker job invoker"
}

resource "google_cloud_run_v2_service_iam_member" "worker_invoker" {
  count    = var.create_workloads ? 1 : 0
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_service.worker[0].name
  role     = "roles/run.invoker"
  member   = "serviceAccount:${google_service_account.jobs_invoker[0].email}"
}

resource "google_cloud_tasks_queue" "auth_delivery" {
  count    = var.create_workloads ? 1 : 0
  project  = var.project_id
  name     = "auth-delivery"
  location = var.jobs_location

  rate_limits {
    max_dispatches_per_second = 1
    max_concurrent_dispatches = 1
  }
  retry_config {
    max_attempts       = 3
    min_backoff        = "10s"
    max_backoff        = "60s"
    max_retry_duration = "120s"
  }
  http_target {
    http_method = "POST"
    uri_override {
      host                      = element(split("/", trimprefix(google_cloud_run_v2_service.worker[0].uri, "https://")), 0)
      scheme                    = "HTTPS"
      uri_override_enforce_mode = "ALWAYS"
      path_override {
        path = "/jobs/auth_email_delivery"
      }
    }
    oidc_token {
      service_account_email = google_service_account.jobs_invoker[0].email
      audience              = google_cloud_run_v2_service.worker[0].uri
    }
  }
}

resource "google_cloud_tasks_queue_iam_member" "api_enqueuer" {
  count    = var.create_workloads ? 1 : 0
  project  = var.project_id
  location = var.jobs_location
  name     = google_cloud_tasks_queue.auth_delivery[0].name
  role     = "roles/cloudtasks.enqueuer"
  member   = "serviceAccount:${google_service_account.runtime["api"].email}"
}

# If staging shows Cloud Tasks still requires actAs to create tasks with queue-level
# tokens, restore serviceAccountUser scoped to this invoker SA and confirm in the runbook.

locals {
  scheduled_jobs = var.create_workloads ? merge({
    # Timeouts mirror the registered Go jobs; attempt deadlines add a 30s margin.
    auth_email_delivery     = { schedule = "* * * * *", timeout = "5s", attempt_deadline = "60s" }        # auth/usecase.DeliveryRunTimeout
    reminders               = { schedule = "*/5 * * * *", timeout = "240s", attempt_deadline = "270s" }   # worker remindersTimeout
    key_reseal              = { schedule = "*/15 * * * *", timeout = "600s", attempt_deadline = "630s" }  # keyrotation.RunTimeout
    records_purge           = { schedule = "0 * * * *", timeout = "600s", attempt_deadline = "630s" }     # worker recordsPurgeTimeout
    revenuecat_events_purge = { schedule = "30 3,15 * * *", timeout = "600s", attempt_deadline = "630s" } # worker subscriptionsPurgeTimeout
    }, var.subscriptions_enabled ? {
    subscriptions_reconcile = { schedule = "*/5 * * * *", timeout = "240s", attempt_deadline = "270s" } # worker subscriptionsReconcileTimeout
  } : {}) : {}
}

resource "google_cloud_scheduler_job" "jobs" {
  for_each         = local.scheduled_jobs
  project          = var.project_id
  region           = var.jobs_location
  name             = "${var.name_prefix}-${each.key}"
  schedule         = each.value.schedule
  time_zone        = "America/Mexico_City"
  attempt_deadline = each.value.attempt_deadline

  retry_config {
    retry_count = 1
  }
  http_target {
    http_method = "POST"
    uri         = "${google_cloud_run_v2_service.worker[0].uri}/jobs/${each.key}"
    oidc_token {
      service_account_email = google_service_account.jobs_invoker[0].email
      audience              = google_cloud_run_v2_service.worker[0].uri
    }
  }
}

# Push reminders (M9-07) use the worker's own identity (Application Default
# Credentials), never a JSON key. The Firebase project may be this project or another.
resource "google_project_iam_member" "worker_fcm" {
  count   = var.fcm_project_id == "" ? 0 : 1
  project = var.fcm_project_id
  role    = "roles/firebasecloudmessaging.admin"
  member  = "serviceAccount:${google_service_account.runtime["worker"].email}"
}

# --- migrate ---------------------------------------------------------------------------

resource "google_cloud_run_v2_job" "migrate" {
  count               = var.create_workloads ? 1 : 0
  project             = var.project_id
  name                = "${var.name_prefix}-migrate"
  location            = var.region
  deletion_protection = var.deletion_protection
  labels              = var.labels

  template {
    task_count  = 1
    parallelism = 1

    template {
      service_account = google_service_account.runtime["migrate"].email
      timeout         = var.migrate_timeout
      max_retries     = 0 # a failed migration is investigated, never retried blindly

      vpc_access {
        egress = "PRIVATE_RANGES_ONLY"
        network_interfaces {
          network    = var.network_name
          subnetwork = var.subnet_name
        }
      }

      volumes {
        name = local.db_ca_volume
        secret {
          secret = google_secret_manager_secret.db_ca.secret_id
          items {
            version = "latest"
            path    = local.db_ca_file
          }
        }
      }

      containers {
        name  = "migrate"
        image = local.placeholder_image
        args  = ["up"]

        volume_mounts {
          name       = local.db_ca_volume
          mount_path = local.db_ca_dir
        }

        # APP_ENV drives the TLS guard and the production break-glass for `down` (F7).
        env {
          name  = "APP_ENV"
          value = var.app_env
        }

        resources {
          limits = {
            cpu    = var.migrate_cpu
            memory = var.migrate_memory
          }
        }

        dynamic "env" {
          for_each = local.secret_env["migrate"]
          content {
            name = env.key
            value_source {
              secret_key_ref {
                secret  = google_secret_manager_secret.this[env.value].secret_id
                version = "latest"
              }
            }
          }
        }
      }
    }
  }

  lifecycle {
    ignore_changes = [
      template[0].template[0].containers[0].image,
      template[0].labels,
      client,
      client_version,
    ]
  }

  depends_on = [
    google_secret_manager_secret_iam_member.accessor,
    google_secret_manager_secret_iam_member.db_ca,
    google_secret_manager_secret_version.db_ca,
  ]
}
