name       = "octoport-test-1"
datacenter = "seoul-test"
data_dir   = "/var/lib/nomad"
bind_addr  = "127.0.0.1"

server {
  enabled          = true
  bootstrap_expect = 1
}

acl {
  enabled = true
}

tls {
  http                   = true
  rpc                    = true
  verify_server_hostname = true
  verify_https_client    = true
  ca_file                = "/etc/nomad.d/tls/ca.pem"
  cert_file              = "/etc/nomad.d/tls/server.pem"
  key_file               = "/etc/nomad.d/tls/server-key.pem"
}

client {
  enabled          = true
  servers          = ["127.0.0.1:4647"]
  max_kill_timeout = "90s"
  reserved {
    memory = 3072
  }
  host_volume "platform-site" {
    path      = "/etc/octoport/platform-site"
    read_only = true
  }
  host_volume "platform-api" {
    path      = "/etc/octoport/platform-api"
    read_only = true
  }
  host_volume "ops-site" {
    path      = "/etc/octoport/ops-site"
    read_only = true
  }
  host_volume "ops-api" {
    path      = "/etc/octoport/ops-api"
    read_only = true
  }
  host_volume "wallet-site" {
    path      = "/etc/octoport/wallet-site"
    read_only = true
  }
  host_volume "wallet-api" {
    path      = "/etc/octoport/wallet-api"
    read_only = true
  }
  host_volume "worker" {
    path      = "/etc/octoport/worker"
    read_only = true
  }
}
plugin "docker" {
  config {
    allow_privileged = false
    volumes {
      enabled = false
    }
  }
}
plugin "raw_exec" {
  config {
    enabled = false
  }
}

advertise {
  http = "127.0.0.1:4646"
  rpc  = "127.0.0.1:4647"
  serf = "127.0.0.1:4648"
}
