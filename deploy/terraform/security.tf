# The dedicated VPC's default group should confer no application connectivity.
resource "aws_default_security_group" "closed" {
  vpc_id = aws_vpc.staging.id
}

resource "aws_security_group" "role" {
  for_each = toset(["platform-web", "platform-api", "ops-web", "ops-api", "worker", "database"])

  name        = "lpmm-staging-${each.key}"
  description = "LP-MM staging ${each.key}"
  vpc_id      = aws_vpc.staging.id
}

locals {
  # Keep both ends of each flow explicit. No incoming client access by default.
  flows = {
    platform    = { source = "platform-web", destination = "platform-api", port = 8080 }
    ops         = { source = "ops-web", destination = "ops-api", port = 8081 }
    platform_db = { source = "platform-api", destination = "database", port = 59871 }
    ops_db      = { source = "ops-api", destination = "database", port = 59871 }
    worker_db   = { source = "worker", destination = "database", port = 59871 }
  }
}

resource "aws_vpc_security_group_ingress_rule" "internal" {
  for_each = local.flows

  security_group_id            = aws_security_group.role[each.value.destination].id
  referenced_security_group_id = aws_security_group.role[each.value.source].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_security_group_egress_rule" "internal" {
  for_each = local.flows

  security_group_id            = aws_security_group.role[each.value.source].id
  referenced_security_group_id = aws_security_group.role[each.value.destination].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}
