# TLS terminates at the existing Node server. Keep the client address intact
# and admit only the matching NLB security group to each trusted web proxy.
resource "aws_security_group" "edge" {
  for_each = local.live_sites
  name     = "lpmm-staging-${each.key}-entry"
  vpc_id   = aws_vpc.staging.id
}

resource "aws_vpc_security_group_ingress_rule" "clients" {
  for_each          = local.live_sites
  security_group_id = aws_security_group.edge[each.key].id
  cidr_ipv4         = each.value.clients
  ip_protocol       = "tcp"
  from_port         = 8443
  to_port           = 8443
}

resource "aws_vpc_security_group_egress_rule" "web" {
  for_each                     = local.live_sites
  security_group_id            = aws_security_group.edge[each.key].id
  referenced_security_group_id = aws_security_group.role["${each.key}-web"].id
  ip_protocol                  = "tcp"
  from_port                    = 8443
  to_port                      = 8443
}

resource "aws_vpc_security_group_ingress_rule" "web" {
  for_each                     = local.live_sites
  security_group_id            = aws_security_group.role["${each.key}-web"].id
  referenced_security_group_id = aws_security_group.edge[each.key].id
  ip_protocol                  = "tcp"
  from_port                    = 8443
  to_port                      = 8443
}

resource "aws_lb" "site" {
  for_each                         = local.live_sites
  name                             = "lpmm-staging-${each.key}"
  internal                         = true
  load_balancer_type               = "network"
  enable_cross_zone_load_balancing = true
  security_groups                  = [aws_security_group.edge[each.key].id]
  subnets                          = [for az in var.zones : aws_subnet.private["app-${az}"].id]
}

resource "aws_lb_target_group" "site" {
  for_each           = local.live_sites
  name               = "lpmm-staging-${each.key}"
  port               = 8443
  protocol           = "TCP"
  target_type        = "instance"
  preserve_client_ip = true
  vpc_id             = aws_vpc.staging.id
  health_check { protocol = "TCP" }
}

resource "aws_lb_target_group_attachment" "site" {
  for_each         = local.live_sites
  target_group_arn = aws_lb_target_group.site[each.key].arn
  target_id        = aws_instance.runtime["${each.key}-web"].id
}

resource "aws_lb_listener" "site" {
  for_each          = local.live_sites
  load_balancer_arn = aws_lb.site[each.key].arn
  port              = 8443
  protocol          = "TCP"
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.site[each.key].arn
  }
}
