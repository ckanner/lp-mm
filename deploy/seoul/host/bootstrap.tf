# Stage non-secret text only. Do not format a disk, install unreviewed binaries or
# start applications before the operator verifies the volume, TLS and release.
locals {
  staged = {
    "/etc/nomad.d/agent.hcl"                     = "agent.hcl"
    "/etc/systemd/system/octoport-nomad.service" = "octoport-nomad.service"
    "/opt/octoport/lpmm.nomad.hcl"               = "lpmm.nomad.hcl"
  }
  cloud_init = join("\n", ["#cloud-config", yamlencode({
    write_files = [for destination, source in local.staged : {
      path        = destination
      owner       = "root:root"
      permissions = "0600"
      content     = file("${path.module}/../nomad/${source}")
    }]
  })])
}
