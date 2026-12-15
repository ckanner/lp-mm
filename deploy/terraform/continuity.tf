resource "aws_backup_vault" "database" {
  for_each      = local.db
  name          = "lpmm-staging-pg19"
  force_destroy = false
  lifecycle { prevent_destroy = true }
}

resource "aws_backup_plan" "database" {
  for_each = local.db
  name     = "lpmm-staging-pg19"
  rule {
    rule_name         = "daily"
    target_vault_name = aws_backup_vault.database[each.key].name
    schedule          = "cron(0 3 * * ? *)"
    lifecycle { delete_after = 35 }
  }
}

resource "aws_iam_role" "backup" {
  for_each = local.db
  name     = "lpmm-staging-backup"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "backup.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = var.staging_account_id } }
    }]
  })
}

resource "aws_iam_role_policy_attachment" "backup" {
  for_each   = local.db
  role       = aws_iam_role.backup[each.key].name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AWSBackupServiceRolePolicyForBackup"
}

resource "aws_backup_selection" "data" {
  for_each     = local.db
  name         = "lpmm-staging-pg19"
  iam_role_arn = aws_iam_role.backup[each.key].arn
  plan_id      = aws_backup_plan.database[each.key].id
  resources    = [aws_ebs_volume.data[each.key].arn]
  depends_on   = [aws_iam_role_policy_attachment.backup]
}

# D4 recipients are confirmed and subscribed independently.
resource "aws_sns_topic" "operations" {
  for_each = local.staging
  name     = "lpmm-staging-operations"
}

resource "aws_cloudwatch_metric_alarm" "machine" {
  for_each            = local.running
  alarm_name          = "lpmm-staging-${each.key}-status"
  namespace           = "AWS/EC2"
  metric_name         = "StatusCheckFailed"
  dimensions          = { InstanceId = aws_instance.runtime[each.key].id }
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 3
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.operations["staging"].arn]
}

resource "aws_cloudwatch_metric_alarm" "entry" {
  for_each            = local.live_sites
  alarm_name          = "lpmm-staging-${each.key}-entry"
  namespace           = "AWS/NetworkELB"
  metric_name         = "HealthyHostCount"
  dimensions          = { LoadBalancer = aws_lb.site[each.key].arn_suffix, TargetGroup = aws_lb_target_group.site[each.key].arn_suffix }
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 3
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.operations["staging"].arn]
}

resource "aws_cloudwatch_metric_alarm" "backup" {
  for_each            = local.db
  alarm_name          = "lpmm-staging-no-completed-backup"
  namespace           = "AWS/Backup"
  metric_name         = "NumberOfBackupJobsCompleted"
  dimensions          = { BackupVaultName = aws_backup_vault.database[each.key].name }
  statistic           = "Sum"
  period              = 86400
  evaluation_periods  = 1
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.operations["staging"].arn]
}
