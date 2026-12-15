mock_provider "aws" {
  override_during = plan
  mock_resource "aws_security_group" { override_during = plan }
  mock_resource "aws_secretsmanager_secret" { override_during = plan }
  mock_resource "aws_cloudwatch_log_group" { override_during = plan }
  mock_resource "aws_vpc_endpoint" { override_during = plan }
  mock_resource "aws_iam_role" {
    override_during = plan
    defaults        = { arn = "arn:aws:iam::123456789012:role/mock" }
  }
  mock_resource "aws_instance" { override_during = plan }
  mock_resource "aws_ebs_volume" {
    override_during = plan
    defaults        = { arn = "arn:aws:ec2:ap-northeast-2:123456789012:volume/vol-bbbbbbbbbbbbbbbbb" }
  }
  mock_resource "aws_backup_plan" { override_during = plan }
  mock_resource "aws_lb" {
    override_during = plan
    defaults        = { arn = "arn:aws:elasticloadbalancing:ap-northeast-2:123456789012:loadbalancer/net/lpmm/aaaaaaaaaaaaaaaa" }
  }
  mock_resource "aws_lb_target_group" {
    override_during = plan
    defaults        = { arn = "arn:aws:elasticloadbalancing:ap-northeast-2:123456789012:targetgroup/lpmm/aaaaaaaaaaaaaaaa" }
  }
  mock_resource "aws_s3_bucket" {
    override_during = plan
    defaults        = { arn = "arn:aws:s3:::mock-staging-review" }
  }
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_availability_zones" {
    defaults = { names = ["ap-northeast-2a", "ap-northeast-2c"] }
  }
  mock_data "aws_ebs_snapshot" {
    defaults = { id = "snap-0aaaaaaaaaaaaaaaa" }
  }
  mock_data "aws_ami" {
    defaults = { id = "ami-0abc1234abc1234ab" }
  }
}

variables {
  staging_account_id = "123456789012"
  region             = "ap-northeast-2"
  zones              = ["ap-northeast-2a", "ap-northeast-2c"]
  vpc_cidr           = "10.20.0.0/16"
}

run "off_by_default" {
  command = plan
  assert {
    condition     = alltrue([for count in [length(aws_lb.site), length(aws_instance.runtime), length(aws_secretsmanager_secret.runtime), length(aws_vpc_endpoint.runtime), length(aws_ebs_volume.data)] : count == 0])
    error_message = "未批准准备工作时只建网络。"
  }
}

run "prepare" {
  command = plan
  variables {
    staging = { sites = {
      platform = { host = "platform.example.test", clients = "10.21.1.0/24" }
      ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
    } }
  }
  assert {
    condition = (
      length(aws_instance.runtime) == 0 && length(aws_lb.site) == 0 &&
      length(aws_iam_role.runtime) == 6 && length(aws_secretsmanager_secret.runtime) == 6 &&
      length(aws_vpc_endpoint.runtime) == 2 &&
      alltrue([for v in aws_vpc_endpoint.runtime : v.vpc_endpoint_type == "Interface" && v.private_dns_enabled]) &&
      alltrue([for k, g in aws_vpc_security_group_egress_rule.services : g.from_port == 443 && g.to_port == 443 && g.cidr_ipv4 == null && g.referenced_security_group_id == aws_security_group.services["staging"].id]) &&
      alltrue([for k, p in aws_iam_role_policy.runtime :
        jsondecode(p.policy).Statement[1].Action == ["secretsmanager:GetSecretValue"] &&
        jsondecode(p.policy).Statement[1].Resource == aws_secretsmanager_secret.runtime[k].arn &&
        jsondecode(p.policy).Statement[1].Condition.StringEquals["aws:SourceVpce"] == aws_vpc_endpoint.runtime["secretsmanager"].id &&
        jsondecode(p.policy).Statement[0].Resource == "${aws_cloudwatch_log_group.runtime[k].arn}:log-stream:*"
      ])
    )
    error_message = "准备阶段仅预置六组身份、私有托管和日志，不得启动实例。"
  }
  assert {
    condition = (
      aws_codepipeline.review["staging"].pipeline_type == "V2" &&
      aws_codepipeline.review["staging"].execution_mode == "QUEUED" &&
      one(aws_codepipeline.review["staging"].stage[0].action).configuration["PollForSourceChanges"] == "false" &&
      one(aws_codepipeline.review["staging"].stage[1].action).provider == "Manual" &&
      one(aws_codepipeline.review["staging"].stage[2].action).configuration["ObjectKey"] == "approved/#{codepipeline.PipelineExecutionId}.zip" &&
      one(aws_s3_bucket_versioning.review["staging"].versioning_configuration).status == "Enabled" &&
      aws_s3_bucket_public_access_block.review["staging"].restrict_public_buckets &&
      alltrue(flatten([for rule in jsondecode(aws_iam_role_policy.review["staging"].policy).Statement :
        [for action in rule.Action : startswith(action, "s3:Get") || contains(["s3:PutObject", "s3:PutObjectTagging"], action)]
      ]))
    )
    error_message = "流水线必须独立人工审批，只能归档受控版本，禁止自动发布。"
  }
}

run "database_only" {
  command = plan
  variables {
    staging = {
      sites = {
        platform = { host = "platform.example.test", clients = "10.21.1.0/24" }
        ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
      }
      database_ami      = "ami-0aaaaaaaaaaaaaaaa"
      database_snapshot = "snap-0aaaaaaaaaaaaaaaa"
    }
  }
  assert {
    condition = (
      length(aws_instance.runtime) == 1 && aws_instance.runtime["database"].disable_api_termination &&
      aws_ebs_volume.data["staging"].encrypted && length(aws_backup_plan.database) == 1 &&
      one(aws_backup_selection.data["staging"].resources) == aws_ebs_volume.data["staging"].arn &&
      length(aws_lb.site) == 0 && length(aws_cloudwatch_metric_alarm.backup) == 1
    )
    error_message = "主库初装阶段仅启动主库并保护数据卷。"
  }
}

run "isolated" {
  command = plan
  variables {
    staging = {
      sites = {
        platform = { host = "platform.example.test", clients = "10.21.1.0/24" }
        ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
      }
      database_ami      = "ami-0aaaaaaaaaaaaaaaa"
      database_snapshot = "snap-0aaaaaaaaaaaaaaaa"
      release = {
        commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        digest = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        images = { backend = "ami-0bbbbbbbbbbbbbbbb", platform = "ami-0cccccccccccccccc", ops = "ami-0dddddddddddddddd" }
      }
    }
  }
  assert {
    condition = (
      length(aws_instance.runtime) == 6 && length(aws_lb.site) == 2 &&
      length(aws_cloudwatch_metric_alarm.entry) == 2 && length(aws_cloudwatch_metric_alarm.machine) == 6 &&
      length(aws_nat_gateway.fixed) == 0 && length(data.aws_ami.approved) == 4 &&
      alltrue([for k, i in aws_instance.runtime :
        !i.associate_public_ip_address && one(i.root_block_device).encrypted && one(i.metadata_options).http_tokens == "required" &&
        one(i.vpc_security_group_ids) == aws_security_group.role[k].id &&
        i.private_ip == local.manifests[k].address &&
        local.manifests[k].database == "10.20.20.10"
      ])
    )
    error_message = "所有实例必须使用专用安全组、加密根卷、IMDSv2 与固定私网地址。"
  }
  assert {
    condition = alltrue([for k, lb in aws_lb.site :
      lb.internal && lb.load_balancer_type == "network" &&
      aws_lb_listener.site[k].port == 8443 && aws_lb_listener.site[k].protocol == "TCP" &&
      aws_lb_target_group.site[k].preserve_client_ip &&
      aws_vpc_security_group_ingress_rule.clients[k].cidr_ipv4 == var.staging.sites[k].clients &&
      aws_vpc_security_group_ingress_rule.web[k].security_group_id == aws_security_group.role["${k}-web"].id &&
      aws_lb_target_group_attachment.site[k].target_id == aws_instance.runtime["${k}-web"].id &&
      local.manifests["${k}-api"].site.web == aws_instance.runtime["${k}-web"].private_ip &&
      local.manifests["${k}-api"].site == local.manifests["${k}-web"].site
    ])
    error_message = "两站的入口、代理源 IP、API 上游和证书域名必须分别一致。"
  }
}

run "public_clients" {
  command = plan
  variables {
    staging = { sites = {
      platform = { host = "platform.example.test", clients = "0.0.0.0/0" }
      ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
    } }
  }
  expect_failures = [var.staging]
}

run "shared_clients" {
  command = plan
  variables {
    staging = { sites = {
      platform = { host = "platform.example.test", clients = "10.21.2.0/24" }
      ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
    } }
  }
  expect_failures = [var.staging]
}

run "unapproved_images" {
  command = plan
  variables {
    staging = {
      sites = {
        platform = { host = "platform.example.test", clients = "10.21.1.0/24" }
        ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
      }
      database_ami      = "ami-0aaaaaaaaaaaaaaaa"
      database_snapshot = "snap-0aaaaaaaaaaaaaaaa"
      release = {
        commit = "main"
        digest = "latest"
        images = { backend = "ami-0bbbbbbbbbbbbbbbb", platform = "ami-0cccccccccccccccc", ops = "ami-0dddddddddddddddd" }
      }
    }
  }
  expect_failures = [var.staging]
}

run "missing_database_snapshot" {
  command = plan
  variables {
    staging = {
      sites = {
        platform = { host = "platform.example.test", clients = "10.21.1.0/24" }
        ops      = { host = "ops.example.test", clients = "10.21.2.0/24" }
      }
      database_ami = "ami-0aaaaaaaaaaaaaaaa"
    }
  }
  expect_failures = [var.staging]
}
