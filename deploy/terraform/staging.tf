# Omit staging for the original network-only plan. Prepare private endpoints,
# secret containers and roles before seeding the database or opening traffic.
variable "staging" {
  type = object({
    sites             = map(object({ host = string, clients = string }))
    database_ami      = optional(string)
    database_snapshot = optional(string)
    release = optional(object({
      commit = string
      digest = string
      images = map(string)
    }))
  })
  default     = null
  description = "C3 批准的隔离环境。两站各自的内网域名与来源 /24，独立的数据库镜像，最后提供经审查的应用版本。"
  validation {
    condition = var.staging == null ? true : try(
      toset(keys(var.staging.sites)) == toset(["platform", "ops"]) &&
      length(distinct([for site in var.staging.sites : site.host])) == 2 &&
      length(distinct([for site in var.staging.sites : site.clients])) == 2 &&
      alltrue([for site in var.staging.sites :
        length(site.host) <= 253 &&
        can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+[a-z]{2,63}$", site.host)) &&
        can(regex("^(10[.]|172[.](1[6-9]|2[0-9]|3[01])[.]|192[.]168[.])", site.clients)) &&
        site.clients == "${cidrhost(site.clients, 0)}/24" &&
        cidrhost("${cidrhost(site.clients, 0)}/16", 0) != cidrhost(var.vpc_cidr, 0)
    ]), false)
    error_message = "两站各需独立的小写内网域名和专属 RFC 1918 /24 网段，禁止与本 VPC 重叠。"
  }
  validation {
    condition = var.staging == null ? true : (
      (var.staging.database_ami == null ? var.staging.database_snapshot == null : (
        can(regex("^ami-[a-f0-9]{17}$", var.staging.database_ami)) &&
        can(regex("^snap-[a-f0-9]{17}$", var.staging.database_snapshot))
      )) &&
      (var.staging.release == null ? true : try(
        var.staging.database_ami != null &&
        can(regex("^[a-f0-9]{40}$", var.staging.release.commit)) &&
        can(regex("^[a-f0-9]{64}$", var.staging.release.digest)) &&
        toset(keys(var.staging.release.images)) == toset(["backend", "platform", "ops"]) &&
        length(distinct(concat(values(var.staging.release.images), [var.staging.database_ami]))) == 4 &&
      alltrue([for image in var.staging.release.images : can(regex("^ami-[a-f0-9]{17}$", image))]), false))
    )
    error_message = "应用需指定独立数据库、后端与两站镜像，及准确的 Git 提交和发布清单摘要。"
  }
}

locals {
  staging    = var.staging == null ? {} : { staging = true }
  sites      = var.staging == null ? {} : var.staging.sites
  db         = try(var.staging.database_ami, null) == null ? {} : local.staging
  candidate  = try(var.staging.release, null)
  live_sites = local.candidate == null ? {} : local.sites
  machines = {
    database     = { tier = "database", slot = 10, package = "database" }
    platform-web = { tier = "app", slot = 31, package = "platform" }
    ops-web      = { tier = "app", slot = 32, package = "ops" }
    platform-api = { tier = "app", slot = 21, package = "backend" }
    ops-api      = { tier = "app", slot = 22, package = "backend" }
    worker       = { tier = "worker", slot = 23, package = "backend" }
  }
  prepared  = { for role, spec in local.machines : role => spec if var.staging != null }
  running   = { for role, spec in local.machines : role => spec if(role == "database" ? length(local.db) > 0 : local.candidate != null) }
  addresses = { for role, spec in local.machines : role => cidrhost(local.private_subnets["${spec.tier}-${var.zones[0]}"].cidr, spec.slot) }
  images    = merge(length(local.db) == 0 ? {} : { database = var.staging.database_ami }, local.candidate == null ? {} : local.candidate.images)
  ports     = { platform = 8080, ops = 8081 }
}

# Verify image provenance independently. Tags alone do not prove authenticity.
data "aws_ami" "approved" {
  for_each = local.images
  owners   = [var.staging_account_id]
  dynamic "filter" {
    for_each = merge({
      image-id                                       = each.value
      is-public                                      = "false"
      state                                          = "available"
      architecture                                   = "x86_64"
      root-device-type                               = "ebs"
      "tag:Package"                                  = each.key
      "tag:Environment"                              = "lpmm-staging"
      }, each.key == "database" ? { "tag:PostgreSQL" = "19.0" } : {
      "tag:Commit"                                   = local.candidate.commit
      "tag:ReleaseDigest"                            = local.candidate.digest
    })
    content {
      name   = filter.key
      values = [filter.value]
    }
  }
}
locals {
  manifests = { for role, spec in local.running : role => {
    role       = role
    region     = var.region
    secret     = aws_secretsmanager_secret.runtime[role].arn
    address    = local.addresses[role]
    database   = local.addresses.database
    db_clients = role == "database" ? [local.addresses["platform-api"], local.addresses["ops-api"], local.addresses.worker] : []
    volume     = role == "database" ? aws_ebs_volume.data["staging"].id : null
    release    = role == "database" ? null : local.candidate.digest
    log_group  = aws_cloudwatch_log_group.runtime[role].name
    site = try({
      host = local.sites[split("-", role)[0]].host
      web  = local.addresses["${split("-", role)[0]}-web"]
      api  = "${local.addresses["${split("-", role)[0]}-api"]}:${local.ports[split("-", role)[0]]}"
    }, null)
  } }
}

resource "aws_instance" "runtime" {
  for_each                    = local.running
  ami                         = data.aws_ami.approved[each.value.package].id
  instance_type               = each.key == "database" ? "m7i.large" : "t3.medium"
  subnet_id                   = aws_subnet.private["${each.value.tier}-${var.zones[0]}"].id
  private_ip                  = local.addresses[each.key]
  vpc_security_group_ids      = [aws_security_group.role[each.key].id]
  associate_public_ip_address = false
  iam_instance_profile        = aws_iam_instance_profile.runtime[each.key].name
  disable_api_termination     = each.key == "database"
  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
    instance_metadata_tags      = "disabled"
  }
  root_block_device {
    encrypted             = true
    volume_type           = "gp3"
    delete_on_termination = true
  }
  user_data_replace_on_change = true
  user_data = join("\n", [
    "#!/bin/sh", "set -eu", "umask 077",
    "echo '${base64encode(jsonencode(local.manifests[each.key]))}' | base64 -d > /etc/lpmm.json",
    each.key == "database" ? join("\n", [
      "echo '/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_${replace(aws_ebs_volume.data["staging"].id, "-", "")} /srv/lpmm ext4 nodev,nosuid,noexec,x-systemd.device-timeout=300s 0 2' >> /etc/fstab",
      "systemctl daemon-reload",
      "systemctl start srv-lpmm.mount"
    ]) : "",
    "systemctl enable --now lpmm.service"
  ])
  tags       = { Name = "lpmm-staging-${each.key}" }
  depends_on = [aws_iam_role_policy.runtime, aws_vpc_endpoint.runtime]
}

data "aws_ebs_snapshot" "seed" {
  for_each = local.db
  owners   = [var.staging_account_id]
  dynamic "filter" {
    for_each = {
      snapshot-id       = var.staging.database_snapshot
      encrypted         = "true"
      status            = "completed"
      "tag:Environment" = "lpmm-staging"
      "tag:PostgreSQL"  = "19.0"
    }
    content {
      name   = filter.key
      values = [filter.value]
    }
  }
}

resource "aws_ebs_volume" "data" {
  for_each          = local.db
  availability_zone = var.zones[0]
  encrypted         = true
  type              = "gp3"
  snapshot_id       = data.aws_ebs_snapshot.seed[each.key].id
  size              = 100
  tags              = { Name = "lpmm-staging-pg19" }
  lifecycle { prevent_destroy = true }
}

resource "aws_volume_attachment" "database" {
  for_each                       = local.db
  device_name                    = "/dev/sdf"
  volume_id                      = aws_ebs_volume.data[each.key].id
  instance_id                    = aws_instance.runtime["database"].id
  stop_instance_before_detaching = true
}

output "private_entries" {
  sensitive = true
  value     = { for site, lb in aws_lb.site : local.sites[site].host => lb.dns_name }
}
