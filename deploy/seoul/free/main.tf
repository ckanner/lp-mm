# Only the new test VPC is managed here. No instances, VPC endpoints, NAT or addresses.
locals {
  name = "octoport-test"
  az   = "ap-northeast-2a"
}

resource "aws_vpc" "test" {
  cidr_block           = "10.20.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = "${local.name}-vpc" }
}

resource "aws_default_security_group" "closed" {
  vpc_id = aws_vpc.test.id
  tags   = { Name = "${local.name}-unused" }
}

resource "aws_internet_gateway" "egress" {
  vpc_id = aws_vpc.test.id
  tags   = { Name = "${local.name}-igw" }
}

resource "aws_subnet" "test" {
  for_each                = { node = "10.20.10.0/24", isolated = "10.20.20.0/24" }
  availability_zone       = local.az
  vpc_id                  = aws_vpc.test.id
  cidr_block              = each.value
  map_public_ip_on_launch = false
  tags                    = { Name = "${local.name}-${each.key}" }
}

resource "aws_route_table" "test" {
  for_each = aws_subnet.test
  vpc_id   = aws_vpc.test.id
  tags     = { Name = "${local.name}-${each.key}" }
}

resource "aws_route" "internet" {
  route_table_id         = aws_route_table.test["node"].id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.egress.id
}

resource "aws_route_table_association" "test" {
  for_each       = aws_subnet.test
  subnet_id      = each.value.id
  route_table_id = aws_route_table.test[each.key].id
}

resource "aws_security_group" "node" {
  name        = "${local.name}-node"
  vpc_id      = aws_vpc.test.id
  description = "SSM and HTTPS egress only. No inbound connections."
  ingress     = []
  egress {
    protocol    = "tcp"
    from_port   = 443
    to_port     = 443
    cidr_blocks = ["0.0.0.0/0"]
    description = "HTTPS and WSS"
  }
  # Mail of the wallet. A security group cannot name the server, octo-egress-mail.service does.
  dynamic "egress" {
    for_each = var.smtp_egress ? [465] : []
    content {
      protocol    = "tcp"
      from_port   = egress.value
      to_port     = egress.value
      cidr_blocks = ["0.0.0.0/0"]
      description = "SMTP over TLS"
    }
  }
  tags = { Name = "${local.name}-node" }
}

resource "aws_iam_role" "node" {
  name = "${local.name}-seoul-node"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy" "session" {
  name = "SessionManager"
  role = aws_iam_role.node.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "ssm:UpdateInstanceInformation",
        "ssmmessages:CreateControlChannel", "ssmmessages:CreateDataChannel",
        "ssmmessages:OpenControlChannel", "ssmmessages:OpenDataChannel"
      ]
      Resource = "*"
    }]
  })
}

resource "aws_iam_instance_profile" "node" {
  name = aws_iam_role.node.name
  role = aws_iam_role.node.name
}
