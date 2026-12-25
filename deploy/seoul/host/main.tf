# Billable root. Review with plan only until compute and address charges are approved.
data "aws_vpc" "test" {
  tags = { Name = "octoport-test-vpc", Project = "octoport", Environment = "test" }
}

data "aws_subnet" "node" {
  vpc_id            = data.aws_vpc.test.id
  availability_zone = "ap-northeast-2a"
  tags              = { Name = "octoport-test-node" }
}

data "aws_security_group" "node" {
  vpc_id = data.aws_vpc.test.id
  name   = "octoport-test-node"
}

data "aws_vpc_security_group_rules" "node" {
  filter {
    name   = "group-id"
    values = [data.aws_security_group.node.id]
  }
}

data "aws_vpc_security_group_rule" "node" {
  for_each               = toset(data.aws_vpc_security_group_rules.node.ids)
  security_group_rule_id = each.value
}

data "aws_iam_instance_profile" "node" {
  name = "octoport-test-seoul-node"
}

# Amazon Linux 2023, explicitly pinned to this x86_64 AMI in Seoul.
data "aws_ami" "node" {
  owners = ["amazon"]
  filter {
    name   = "image-id"
    values = ["ami-0cf9372f49658108b"]
  }
  filter {
    name   = "architecture"
    values = ["x86_64"]
  }
}

resource "aws_instance" "node" {
  ami                         = data.aws_ami.node.id
  instance_type               = "t3a.large"
  user_data                   = local.cloud_init
  subnet_id                   = data.aws_subnet.node.id
  vpc_security_group_ids      = [data.aws_security_group.node.id, aws_security_group.edge.id]
  iam_instance_profile        = data.aws_iam_instance_profile.node.name
  associate_public_ip_address = false
  monitoring                  = false
  tags                        = { Name = "octoport-test-nomad" }

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
    instance_metadata_tags      = "disabled"
  }
  credit_specification {
    cpu_credits = "standard"
  }
  root_block_device {
    volume_type           = "gp3"
    volume_size           = 20
    encrypted             = true
    delete_on_termination = true
    tags                  = { Name = "octoport-test-root" }
  }
  lifecycle {
    # EIP association makes EC2 report public IP=true after first launch.
    # cloud-init stages files on first boot. Reconcile file changes through SSM.
    prevent_destroy = true
    ignore_changes  = [associate_public_ip_address, user_data]
    precondition {
      condition = (
        data.aws_vpc.test.cidr_block == "10.20.0.0/16" &&
        data.aws_subnet.node.cidr_block == "10.20.10.0/24" &&
        !data.aws_subnet.node.map_public_ip_on_launch &&
        # 465 only while the network root has smtp_egress on.
        contains(["443", "443,465"], join(",", sort([for r in data.aws_vpc_security_group_rule.node : tostring(r.from_port)]))) &&
        alltrue([for r in data.aws_vpc_security_group_rule.node : r.is_egress && r.ip_protocol == "tcp" && r.to_port == r.from_port && r.cidr_ipv4 == "0.0.0.0/0"]) &&
        data.aws_iam_instance_profile.node.role_name == "octoport-test-seoul-node"
      )
      error_message = "测试网络、实例身份或零入站边界不符。"
    }
  }
}

resource "aws_ebs_volume" "postgres" {
  availability_zone = data.aws_subnet.node.availability_zone
  type              = "gp3"
  size              = 40
  encrypted         = true
  tags              = { Name = "octoport-test-pg19" }
  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_volume_attachment" "postgres" {
  device_name = "/dev/sdf"
  volume_id   = aws_ebs_volume.postgres.id
  instance_id = aws_instance.node.id
}

resource "aws_eip" "egress" {
  domain = "vpc"
  tags   = { Name = "octoport-test-egress" }
}

resource "aws_eip_association" "egress" {
  instance_id         = aws_instance.node.id
  allocation_id       = aws_eip.egress.id
  allow_reassociation = false
}
