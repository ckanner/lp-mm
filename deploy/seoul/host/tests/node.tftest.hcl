mock_provider "aws" {
  override_during = plan
  mock_data "aws_vpc" {
    defaults = { cidr_block = "10.20.0.0/16" }
  }
  mock_data "aws_subnet" {
    defaults = { cidr_block = "10.20.10.0/24", map_public_ip_on_launch = false }
  }
  mock_data "aws_iam_instance_profile" {
    defaults = { role_name = "octoport-test-seoul-node" }
  }
  mock_data "aws_vpc_security_group_rules" {
    defaults = { ids = ["sgr-0123456789abcdef0"] }
  }
  mock_data "aws_vpc_security_group_rule" {
    defaults = { is_egress = true, ip_protocol = "tcp", from_port = 443, to_port = 443, cidr_ipv4 = "0.0.0.0/0" }
  }
}
variables {
  account_id = "000000000000"
}
run "single_node" {
  command = plan
  assert {
    condition = (
      !aws_instance.node.associate_public_ip_address &&
      aws_instance.node.instance_type == "t3a.large" &&
      aws_instance.node.credit_specification[0].cpu_credits == "standard" &&
      aws_instance.node.metadata_options[0].http_tokens == "required" &&
      aws_instance.node.metadata_options[0].http_put_response_hop_limit == 1 &&
      aws_instance.node.root_block_device[0].encrypted &&
      aws_instance.node.root_block_device[0].volume_size == 20 &&
      aws_ebs_volume.postgres.encrypted && aws_ebs_volume.postgres.size == 40 &&
      length(local.cloud_init) < 16384 && length(yamldecode(local.cloud_init).write_files) == 3
    )
    error_message = "机型、费用、磁盘、IMDS 或引导材料与评审基线不符。"
  }
}
run "only_platform_https" {
  command = plan
  assert {
    condition = (
      length(aws_security_group.edge.ingress) == 1 &&
      length(aws_security_group.edge.egress) == 0 &&
      alltrue([for r in aws_security_group.edge.ingress :
        r.protocol == "tcp" && r.from_port == 443 && r.to_port == 443 &&
        length(r.cidr_blocks) == 1 && contains(r.cidr_blocks, "0.0.0.0/0") &&
        r.ipv6_cidr_blocks == null && r.security_groups == null && r.prefix_list_ids == null && r.self != true
      ])
    )
    error_message = "公网只允许 IPv4 TCP 443。"
  }
}
run "deny_public_ingress" {
  command = plan
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef0"]
    values = { is_egress = false }
  }
  expect_failures = [aws_instance.node]
}
run "deny_extra_rule" {
  command = plan
  override_data {
    target = data.aws_vpc_security_group_rules.node
    values = { ids = ["sgr-0123456789abcdef0", "sgr-0123456789abcdef1"] }
  }
  expect_failures = [aws_instance.node]
}
run "allow_mail_rule" {
  command = plan
  override_data {
    target = data.aws_vpc_security_group_rules.node
    values = { ids = ["sgr-0123456789abcdef0", "sgr-0123456789abcdef1"] }
  }
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef0"]
    values = { is_egress = true, ip_protocol = "tcp", from_port = 443, to_port = 443, cidr_ipv4 = "0.0.0.0/0" }
  }
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef1"]
    values = { is_egress = true, ip_protocol = "tcp", from_port = 465, to_port = 465, cidr_ipv4 = "0.0.0.0/0" }
  }
}
run "deny_other_port" {
  command = plan
  override_data {
    target = data.aws_vpc_security_group_rules.node
    values = { ids = ["sgr-0123456789abcdef0", "sgr-0123456789abcdef1"] }
  }
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef0"]
    values = { is_egress = true, ip_protocol = "tcp", from_port = 443, to_port = 443, cidr_ipv4 = "0.0.0.0/0" }
  }
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef1"]
    values = { is_egress = true, ip_protocol = "tcp", from_port = 25, to_port = 25, cidr_ipv4 = "0.0.0.0/0" }
  }
  expect_failures = [aws_instance.node]
}
run "deny_mail_alone" {
  command = plan
  override_data {
    target = data.aws_vpc_security_group_rule.node["sgr-0123456789abcdef0"]
    values = { is_egress = true, ip_protocol = "tcp", from_port = 465, to_port = 465, cidr_ipv4 = "0.0.0.0/0" }
  }
  expect_failures = [aws_instance.node]
}
