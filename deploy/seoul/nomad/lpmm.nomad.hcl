variable "images" {
  type = object({
    backend  = string
    platform = string
    ops      = string
    wallet   = string
  })
  validation {
    condition     = length([for img in values(var.images) : img if regex_replace(img, "^[a-z0-9][a-z0-9./:_-]+@sha256:[a-f0-9]{64}$", "") != img]) == 4
    error_message = "Supply all four reviewed images by digest."
  }
}

# Where the worker takes its prices from. No default, so a job without it is not published.
# octo-egress.service has to run with the same value.
variable "market" {
  type = string
  validation {
    condition     = contains(["multi", "testnet"], var.market)
    error_message = "Name the market source, multi or testnet."
  }
}

# Closed by default. Replace the institution services first, then open the
# wallet as a separate change that can be reverted without touching them.
variable "wallet_enabled" {
  type    = bool
  default = false
}

# Accounts of the wallet: its API reads /srv/lpmm/wallet.json, which holds the keys of the
# customers and the mail login. Only this path is named here. Needs wallet_enabled as well.
variable "wallet_file" {
  type    = bool
  default = false
}

# The one mail server that the wallet API may reach, through octo-egress-mail.service on the
# gateway of its network. That service has to run with the same name. Needs wallet_file as well.
variable "wallet_smtp_host" {
  type    = string
  default = ""
  validation {
    condition     = var.wallet_smtp_host == "" || regex_replace(var.wallet_smtp_host, "^([a-z0-9]([a-z0-9-]*[a-z0-9])?[.])+[a-z]([a-z0-9-]*[a-z0-9])?$", "") != var.wallet_smtp_host
    error_message = "Name one mail server in lower case, without a port, or leave it empty."
  }
}

# MiB for the wallet API once it reads the file. Take what check_container.py --accounts measured.
variable "wallet_api_memory" {
  type    = number
  default = 112
  validation {
    condition     = var.wallet_api_memory >= 112 && var.wallet_api_memory <= 256
    error_message = "Give the wallet API between 112 and 256 MiB."
  }
}

# A third change, once the store and the scanner exist. Its group needs a volume
# in agent.hcl, a certificate for the database and a way out to both of them, see
# deploy/README.md. It does nothing without wallet_enabled.
variable "wallet_documents_enabled" {
  type    = bool
  default = false
}

# A fourth change, once there is an account at the provider of identity reviews. Its
# group needs the same three things and a way out to that provider, see
# deploy/README.md. It does nothing without wallet_enabled.
variable "wallet_channels_enabled" {
  type    = bool
  default = false
}

# Permit an ops-only patch without restarting the trading API or worker. Every
# backend checks the exact schema, so never keep it across a migration.
variable "ops_backend" {
  type    = string
  default = ""
  validation {
    condition     = var.ops_backend == "" || regex_replace(var.ops_backend, "^[a-z0-9][a-z0-9./:_-]+@sha256:[a-f0-9]{64}$", "") != var.ops_backend
    error_message = "Pin the optional ops API image by digest."
  }
}

locals {
  # The proxy on the gateway of the worker network admits these names and nothing else.
  sources = concat(
    ["www.bitstamp.net", "api.kraken.com", "api.exchange.coinbase.com"],
    [for name in ["data-stream.binance.vision"] : name if var.market == "multi"],
    [for name in ["stream.testnet.binance.vision", "testnet.binance.vision"] : name if var.market == "testnet"]
  )
  wallet = {
    wallet = {
      ip     = "172.28.24.31"
      api    = "172.28.24.21:8082"
      origin = "https://wallet.localhost:15175"
      # Both processes admit four attachments of 5 MiB at a time. Measured by
      # check_container.py, together with the option of Node below, which collects
      # forwarded bytes early instead of keeping some 64 MiB of them.
      memory = { site = 112, api = 112 }
      node   = "--max-semi-space-size=1"
    }
  }
  sites = merge({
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
  }, { for k, s in local.wallet : k => s if var.wallet_enabled })
  roles = merge(
    { for k, s in local.sites : "${k}-site" => {
      image = var.images[k]
      ip    = s.ip
      net   = k
      args  = []
      env = merge({
        LPMM_SITE_LISTEN = s.ip
        LPMM_SITE_PORT   = "8443"
        LPMM_SITE_ORIGIN = s.origin
        LPMM_SITE_API    = "https://${s.api}"
        LPMM_SITE_CERT   = "/srv/lpmm/crt"
        LPMM_SITE_KEY    = "/srv/lpmm/key"
        LPMM_SITE_CA     = "/srv/lpmm/ca"
      }, { for name in ["NODE_OPTIONS"] : name => s.node if k == "wallet" })
      memory = try(s.memory.site, 384)
    } },
    { for k, s in local.sites : "${k}-api" => {
      image = k == "ops" && var.ops_backend != "" ? var.ops_backend : var.images.backend
      ip    = split(":", s.api)[0]
      net   = k
      args = concat(["--action", k, "--${k}", s.api, "--${k}-origin", s.origin, "--${k}-proxy", s.ip],
        [for part in ["--wallet-file", "/srv/lpmm/wallet.json"] : part if k == "wallet" && var.wallet_file],
        # Part of the image. Without the keys and the store of the documents nothing uses it.
      [for part in ["--preview-dir", "/page"] : part if k == "ops"])
      # The binary keeps both institution switches off unless set by name. A password hash takes
      # 19 MiB beside four attachments, so the wallet collects garbage before it reaches its limit.
      env = merge({ for name in ["LPMM_ENABLE_OTC_DESK", "LPMM_ENABLE_INSTITUTION_CREDIT"] : name => "true" if k == "platform" },
      { for name in ["GOMEMLIMIT"] : name => "56MiB" if k == "wallet" && var.wallet_file })
      memory = k == "wallet" && var.wallet_file ? var.wallet_api_memory : try(s.memory.api, 768)
      hosts  = k == "wallet" && var.wallet_file && var.wallet_smtp_host != "" ? ["${var.wallet_smtp_host}:172.28.24.1"] : null
    } },
    # Checks the documents of the customers. It listens nowhere.
    { for name in ["wallet-documents"] : name => {
      image  = var.images.backend
      ip     = "172.28.24.22"
      net    = "wallet"
      args   = ["--action", name, "--wallet-file", "/srv/lpmm/wallet.json"]
      env    = {}
      memory = 112
    } if var.wallet_enabled && var.wallet_documents_enabled },
    # Takes approved applications to the provider of identity reviews and asks for
    # its decisions. It listens nowhere.
    { for name in ["wallet-channels"] : name => {
      image = var.images.backend
      ip    = "172.28.24.23"
      net   = "wallet"
      args  = ["--action", name, "--wallet-file", "/srv/lpmm/wallet.json"]
      # Two copies of a document of 5 MiB and the request are held at a time. TestMemory
      # of the adapter reads both numbers and sends as much under this limit.
      env    = { GOMEMLIMIT = "64MiB" }
      memory = 112
    } if var.wallet_enabled && var.wallet_channels_enabled },
    {
      worker = {
        image  = var.images.backend
        ip     = "172.28.22.23"
        net    = "worker"
        args   = concat(["--action", "worker", "--market", var.market], [for flag in ["--testnet-file", "/srv/lpmm/spot-testnet.json"] : flag if var.market == "testnet"])
        env    = {}
        memory = 1024
        hosts  = [for name in local.sources : "${name}:172.28.22.1"]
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
        # The worker ends when it cannot read its account twice in a row. It has to come back by itself once the source does.
        mode = group.key == "worker" ? "delay" : "fail"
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
          extra_hosts     = try(group.value.hosts, null)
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
