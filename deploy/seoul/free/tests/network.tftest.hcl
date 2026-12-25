mock_provider "aws" {
  override_during = plan
  mock_resource "aws_route_table" { override_during = plan }
}
variables {
  account_id = "000000000000"
}
run "free_only" {
  command = plan
  assert {
    condition = (
      length(aws_security_group.node.ingress) == 0 &&
      length(aws_security_group.node.egress) == 1 &&
      alltrue([for r in aws_security_group.node.egress : r.protocol == "tcp" && r.from_port == 443 && r.to_port == 443]) &&
      alltrue([for s in aws_subnet.test : !s.map_public_ip_on_launch]) &&
      aws_route.internet.route_table_id == aws_route_table.test["node"].id
    )
    error_message = "禁止入站、非 HTTPS 出站或子网自动分配公网 IP。"
  }
  assert {
    condition = toset(jsondecode(aws_iam_role_policy.session.policy).Statement[0].Action) == toset([
      "ssm:UpdateInstanceInformation",
      "ssmmessages:CreateControlChannel", "ssmmessages:CreateDataChannel",
      "ssmmessages:OpenControlChannel", "ssmmessages:OpenDataChannel"
    ])
    error_message = "实例仅允许会话所需操作。"
  }
}
run "mail_is_separate" {
  command = plan
  variables { smtp_egress = true }
  assert {
    condition = (
      length(aws_security_group.node.ingress) == 0 &&
      join(",", sort([for r in aws_security_group.node.egress : "${r.protocol}/${r.from_port}-${r.to_port}"])) == "tcp/443-443,tcp/465-465"
    )
    error_message = "打开发信出站时只能多出 TCP 465。"
  }
}
