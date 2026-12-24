variable "images" {
  type = object({
    backend  = string
    platform = string
    ops      = string
  })
  validation {
    condition     = length([for img in values(var.images) : img if regex_replace(img, "^[a-z0-9][a-z0-9./:_-]+@sha256:[a-f0-9]{64}$", "") != img]) == 3
    error_message = "Supply all three reviewed images by digest."
  }
}

# Permit an ops-only patch without restarting the trading API or worker.
variable "ops_backend" {
  type    = string
  default = ""
  validation {
    condition     = var.ops_backend == "" || regex_replace(var.ops_backend, "^[a-z0-9][a-z0-9./:_-]+@sha256:[a-f0-9]{64}$", "") != var.ops_backend
    error_message = "Pin the optional ops API image by digest."
  }
}

locals {
  sites = {
    platform = {
      ip     = "172.28.20.31"
      api    = "172.28.20.21:8080"
      origin = "https://octo-test.example.test"
    }
    ops = {
      ip     = "172.28.21.32"
      api    = "172.28.21.22:8081"
      origin = "https://ops.localhost:15174"
    }
  }
  roles = merge(
    { for k, s in local.sites : "${k}-site" => {
      image = var.images[k]
      ip    = s.ip
      net   = k
      args  = []
      env = {
        LPMM_SITE_LISTEN = s.ip
        LPMM_SITE_PORT   = "8443"
        LPMM_SITE_ORIGIN = s.origin
        LPMM_SITE_API    = "https://${s.api}"
        LPMM_SITE_CERT   = "/srv/lpmm/crt"
        LPMM_SITE_KEY    = "/srv/lpmm/key"
        LPMM_SITE_CA     = "/srv/lpmm/ca"
      }
      memory = 384
    } },
    { for k, s in local.sites : "${k}-api" => {
      image  = k == "ops" && var.ops_backend != "" ? var.ops_backend : var.images.backend
      ip     = split(":", s.api)[0]
      net    = k
      args   = ["--action", k, "--${k}", s.api, "--${k}-origin", s.origin, "--${k}-proxy", s.ip]
      # The binary keeps both institution switches off unless set by name.
      env    = { for name in ["LPMM_ENABLE_OTC_DESK", "LPMM_ENABLE_INSTITUTION_CREDIT"] : name => "true" if k == "platform" }
      memory = 768
    } },
    {
      worker = {
        image  = var.images.backend
        ip     = "172.28.22.23"
        net    = "worker"
        args   = ["--action", "worker"]
        env    = {}
        memory = 1024
      }
    }
  )
}

job "octoport-test" {
  datacenters = ["seoul-test"]
  type        = "service"
  dynamic "group" {
    for_each = local.roles
    labels   = [group.key]
    content {
      count = 1
      update {
        max_parallel = 1
        canary       = 0
        auto_revert  = false
      }
      volume "runtime" {
        type      = "host"
        source    = group.key
        read_only = true
      }
      restart {
        attempts = 3
        interval = "10m"
        delay    = "15s"
        mode     = "fail"
      }
      reschedule {
        attempts  = 0
        unlimited = false
      }
      task "run" {
        driver       = "docker"
        user         = "65532:65532"
        kill_timeout = "60s"
        env          = group.value.env
        volume_mount {
          volume      = "runtime"
          destination = "/srv/lpmm"
          read_only   = true
        }
        config {
          image           = group.value.image
          args            = group.value.args
          network_mode    = "octoport-${group.value.net}"
          ipv4_address    = group.value.ip
          readonly_rootfs = true
          security_opt    = ["no-new-privileges"]
          cap_drop        = ["ALL"]
        }
        resources {
          cpu    = 300
          memory = group.value.memory
        }
      }
    }
  }
}
