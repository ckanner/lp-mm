resource "aws_secretsmanager_secret" "runtime" {
  for_each                = local.prepared
  name                    = "lpmm/staging/${each.key}"
  recovery_window_in_days = 30
}

resource "aws_cloudwatch_log_group" "runtime" {
  for_each          = local.prepared
  name              = "/lpmm/staging/${each.key}"
  retention_in_days = 30
  skip_destroy      = true
}

resource "aws_iam_role" "runtime" {
  for_each = local.prepared
  name     = "lpmm-staging-${each.key}"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_instance_profile" "runtime" {
  for_each = local.prepared
  name     = aws_iam_role.runtime[each.key].name
  role     = aws_iam_role.runtime[each.key].name
}

locals {
  access = {
    secretsmanager = { actions = ["secretsmanager:GetSecretValue"], resources = { for k, v in aws_secretsmanager_secret.runtime : k => v.arn } }
    logs           = { actions = ["logs:CreateLogStream", "logs:PutLogEvents"], resources = { for k, v in aws_cloudwatch_log_group.runtime : k => "${v.arn}:log-stream:*" } }
  }
}

resource "aws_iam_role_policy" "runtime" {
  for_each = local.prepared
  name     = "local-runtime"
  role     = aws_iam_role.runtime[each.key].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [for svc, acl in local.access : {
      Effect    = "Allow"
      Action    = acl.actions
      Resource  = acl.resources[each.key]
      Condition = { StringEquals = { "aws:SourceVpce" = aws_vpc_endpoint.runtime[svc].id } }
    }]
  })
}

resource "aws_security_group" "services" {
  for_each = local.staging
  name     = "lpmm-staging-endpoints"
  vpc_id   = aws_vpc.staging.id
}

resource "aws_vpc_endpoint" "runtime" {
  for_each            = { for svc, acl in local.access : svc => acl if var.staging != null }
  vpc_id              = aws_vpc.staging.id
  service_name        = "com.amazonaws.${var.region}.${each.key}"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = [for az in var.zones : aws_subnet.private["app-${az}"].id]
  security_group_ids  = [aws_security_group.services["staging"].id]
  private_dns_enabled = true
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [for role, arn in each.value.resources : {
      Effect    = "Allow"
      Principal = { AWS = aws_iam_role.runtime[role].arn }
      Action    = each.value.actions
      Resource  = arn
    }]
  })
}

resource "aws_vpc_security_group_ingress_rule" "services" {
  for_each                     = local.prepared
  security_group_id            = aws_security_group.services["staging"].id
  referenced_security_group_id = aws_security_group.role[each.key].id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "services" {
  for_each                     = local.prepared
  security_group_id            = aws_security_group.role[each.key].id
  referenced_security_group_id = aws_security_group.services["staging"].id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}
