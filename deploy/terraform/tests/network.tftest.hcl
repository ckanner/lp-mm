mock_provider "aws" {
  override_during = plan

  mock_resource "aws_vpc" { override_during = plan }
  mock_resource "aws_subnet" { override_during = plan }
  mock_resource "aws_route_table" { override_during = plan }
  mock_resource "aws_security_group" { override_during = plan }
  mock_resource "aws_nat_gateway" { override_during = plan }
  mock_resource "aws_internet_gateway" { override_during = plan }
  mock_resource "aws_eip" { override_during = plan }

  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_availability_zones" {
    defaults = { names = ["ap-northeast-2a", "ap-northeast-2c"] }
  }
}

variables {
  staging_account_id = "123456789012"
  region             = "ap-northeast-2"
  zones              = ["ap-northeast-2a", "ap-northeast-2c"]
  vpc_cidr           = "10.20.0.0/16"
}

run "private_only" {
  command = plan

  assert {
    condition = (
      length(aws_subnet.private) == 6 &&
      length(distinct([for subnet in aws_subnet.private : subnet.cidr_block])) == 6 &&
      alltrue(flatten([for tier in ["app", "worker", "database"] : [
        for az in var.zones : (
          aws_subnet.private["${tier}-${az}"].availability_zone == az &&
          !aws_subnet.private["${tier}-${az}"].map_public_ip_on_launch &&
          aws_route_table_association.private["${tier}-${az}"].subnet_id == aws_subnet.private["${tier}-${az}"].id &&
          aws_route_table_association.private["${tier}-${az}"].route_table_id == aws_route_table.private[tier].id
        )
      ]]))
    )
    error_message = "三组双区私网须分开路由并禁止自动公网 IP。"
  }

  assert {
    condition = (
      length(aws_route.worker) + length(aws_route.internet) + length(aws_route_table.nat) +
      length(aws_internet_gateway.nat) + length(aws_subnet.nat) + length(aws_nat_gateway.fixed) +
      length(aws_eip.nat) == 0 && output.reserved_ipv4 == null
    )
    error_message = "默认不得创建公网出口。"
  }

  assert {
    condition = (
      length(aws_security_group.role) == 6 &&
      length(aws_vpc_security_group_ingress_rule.internal) == 5 &&
      length(aws_vpc_security_group_egress_rule.internal) == 5 &&
      alltrue([for key, rule in {
        platform    = ["platform-web", "platform-api", 8080]
        ops         = ["ops-web", "ops-api", 8081]
        platform_db = ["platform-api", "database", 59871]
        ops_db      = ["ops-api", "database", 59871]
        worker_db   = ["worker", "database", 59871]
        } : (
        aws_vpc_security_group_ingress_rule.internal[key].security_group_id == aws_security_group.role[rule[1]].id &&
        aws_vpc_security_group_ingress_rule.internal[key].referenced_security_group_id == aws_security_group.role[rule[0]].id &&
        aws_vpc_security_group_egress_rule.internal[key].security_group_id == aws_security_group.role[rule[0]].id &&
        aws_vpc_security_group_egress_rule.internal[key].referenced_security_group_id == aws_security_group.role[rule[1]].id &&
        alltrue([for link in [aws_vpc_security_group_ingress_rule.internal[key], aws_vpc_security_group_egress_rule.internal[key]] :
          link.cidr_ipv4 == null && link.cidr_ipv6 == null && link.ip_protocol == "tcp" && link.from_port == rule[2] && link.to_port == rule[2]
        ])
      )])
    )
    error_message = "只允许两站分别访问对应 API，两个 API 和 worker 访问主库。"
  }
}

run "reserved_egress" {
  command = plan
  variables {
    reserve_nat = true
  }

  assert {
    condition = (
      length(aws_nat_gateway.fixed) == 1 && length(aws_eip.nat) == 1 &&
      aws_nat_gateway.fixed[0].connectivity_type == "public" &&
      aws_route.internet[0].destination_cidr_block == "0.0.0.0/0" &&
      aws_route.worker[0].destination_cidr_block == "0.0.0.0/0" &&
      aws_nat_gateway.fixed[0].allocation_id == aws_eip.nat[0].id &&
      aws_nat_gateway.fixed[0].subnet_id == aws_subnet.nat[0].id &&
      aws_subnet.nat[0].availability_zone == var.zones[0] &&
      !aws_subnet.nat[0].map_public_ip_on_launch &&
      aws_route_table_association.nat[0].subnet_id == aws_subnet.nat[0].id &&
      aws_route_table_association.nat[0].route_table_id == aws_route_table.nat[0].id &&
      aws_route.internet[0].route_table_id == aws_route_table.nat[0].id &&
      aws_route.internet[0].gateway_id == aws_internet_gateway.nat[0].id &&
      aws_route.worker[0].nat_gateway_id == aws_nat_gateway.fixed[0].id &&
      aws_route.worker[0].route_table_id == aws_route_table.private["worker"].id &&
      length(aws_vpc_security_group_egress_rule.internal) == 5 &&
      aws_vpc_security_group_egress_rule.internal["worker_db"].security_group_id == aws_security_group.role["worker"].id &&
      aws_vpc_security_group_egress_rule.internal["worker_db"].referenced_security_group_id == aws_security_group.role["database"].id &&
      output.reserved_ipv4 == aws_eip.nat[0].public_ip
    )
    error_message = "预留出口的私网路由仅属于 worker，不能随之放行公网访问。"
  }

  assert {
    condition = (
      length(aws_route_table_association.private) == 6 &&
      alltrue(flatten([for tier in ["app", "worker", "database"] : [
        for az in var.zones : (
          !aws_subnet.private["${tier}-${az}"].map_public_ip_on_launch &&
          aws_route_table_association.private["${tier}-${az}"].subnet_id == aws_subnet.private["${tier}-${az}"].id &&
          aws_route_table_association.private["${tier}-${az}"].route_table_id == aws_route_table.private[tier].id
        )
      ]]))
    )
    error_message = "预留 NAT 时两个可用区的六个私网子网仍须绑定各自分层路由表。"
  }
}

run "wrong_account" {
  command = plan
  variables {
    staging_account_id = "222222222222"
  }
  expect_failures = [aws_vpc.staging]
}

run "unknown_zone" {
  command = plan
  variables {
    zones = ["ap-northeast-2a", "ap-northeast-2b"]
  }
  expect_failures = [aws_vpc.staging]
}

run "one_zone" {
  command = plan
  variables {
    zones = ["ap-northeast-2a", "ap-northeast-2a"]
  }
  expect_failures = [var.zones]
}

run "mixed_regions" {
  command = plan
  variables {
    zones = ["ap-northeast-2a", "ap-northeast-1a"]
  }
  expect_failures = [var.zones]
}

run "public_range" {
  command = plan
  variables {
    vpc_cidr = "172.32.0.0/16"
  }
  expect_failures = [var.vpc_cidr]
}
