data "aws_caller_identity" "current" {}

data "aws_availability_zones" "regional" {
  state = "available"

  filter {
    name   = "zone-type"
    values = ["availability-zone"]
  }
}

resource "aws_vpc" "staging" {
  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = { Name = "lpmm-staging" }

  lifecycle {
    precondition {
      condition     = data.aws_caller_identity.current.account_id == var.staging_account_id
      error_message = "当前身份与指定的测试账号不符。"
    }
    precondition {
      condition     = alltrue([for az in var.zones : contains(data.aws_availability_zones.regional.names, az)])
      error_message = "指定区域中未找到两个已启用的标准可用区。"
    }
  }
}

locals {
  private_subnets = merge([
    for tier, offset in { app = 0, worker = 10, database = 20 } : {
      for index, az in var.zones : "${tier}-${az}" => {
        tier = tier
        zone = az
        cidr = cidrsubnet(var.vpc_cidr, 8, offset + index)
      }
    }
  ]...)
}

resource "aws_subnet" "private" {
  for_each = local.private_subnets

  vpc_id                  = aws_vpc.staging.id
  availability_zone       = each.value.zone
  cidr_block              = each.value.cidr
  map_public_ip_on_launch = false

  tags = { Name = "lpmm-staging-${each.key}", Tier = each.value.tier }
}

resource "aws_route_table" "private" {
  for_each = toset(["app", "worker", "database"])

  vpc_id = aws_vpc.staging.id
  tags   = { Name = "lpmm-staging-${each.key}" }
}

resource "aws_route_table_association" "private" {
  for_each = local.private_subnets

  subnet_id      = aws_subnet.private[each.key].id
  route_table_id = aws_route_table.private[each.value.tier].id
}
