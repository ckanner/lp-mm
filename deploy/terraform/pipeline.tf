# This pipeline promotes a reviewed manifest only. Its role cannot deploy,
# read application secrets or modify the database.
locals {
  review = "lpmm-staging-review"
}

resource "aws_s3_bucket" "review" {
  for_each      = local.staging
  bucket_prefix = "lpmm-staging-review-"
  force_destroy = false
}

resource "aws_s3_bucket_versioning" "review" {
  for_each = local.staging
  bucket   = aws_s3_bucket.review[each.key].id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "review" {
  for_each = local.staging
  bucket   = aws_s3_bucket.review[each.key].id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}

resource "aws_s3_bucket_public_access_block" "review" {
  for_each                = local.staging
  bucket                  = aws_s3_bucket.review[each.key].id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_policy" "review" {
  for_each = local.staging
  bucket   = aws_s3_bucket.review[each.key].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Deny"
      Principal = "*"
      Action    = "s3:*"
      Resource  = [aws_s3_bucket.review[each.key].arn, "${aws_s3_bucket.review[each.key].arn}/*"]
      Condition = { Bool = { "aws:SecureTransport" = "false" } }
    }]
  })
  depends_on = [aws_s3_bucket_public_access_block.review]
}

resource "aws_iam_role" "review" {
  for_each = local.staging
  name     = local.review
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "codepipeline.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = var.staging_account_id,
      "aws:SourceArn" = "arn:aws:codepipeline:${var.region}:${var.staging_account_id}:${local.review}" } }
    }]
  })
}

resource "aws_iam_role_policy" "review" {
  for_each = local.staging
  name     = "review-artifact-only"
  role     = aws_iam_role.review[each.key].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["s3:GetBucketVersioning", "s3:GetBucketAcl", "s3:GetBucketLocation"]
        Resource = aws_s3_bucket.review[each.key].arn
      },
      {
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:GetObjectVersion", "s3:GetObjectTagging", "s3:GetObjectVersionTagging"]
        Resource = ["${aws_s3_bucket.review[each.key].arn}/incoming/staging.zip", "${aws_s3_bucket.review[each.key].arn}/${local.review}/*"]
      },
      {
        Effect   = "Allow"
        Action   = ["s3:PutObject", "s3:PutObjectTagging"]
        Resource = ["${aws_s3_bucket.review[each.key].arn}/${local.review}/*", "${aws_s3_bucket.review[each.key].arn}/approved/*"]
      }
    ]
  })
}

resource "aws_codepipeline" "review" {
  for_each       = local.staging
  name           = local.review
  pipeline_type  = "V2"
  execution_mode = "QUEUED"
  role_arn       = aws_iam_role.review[each.key].arn
  artifact_store {
    type     = "S3"
    location = aws_s3_bucket.review[each.key].id
  }
  stage {
    name = "Candidate"
    action {
      name             = "VersionedManifest"
      category         = "Source"
      owner            = "AWS"
      provider         = "S3"
      version          = "1"
      namespace        = "SourceVariables"
      output_artifacts = ["Manifest"]
      configuration = {
        S3Bucket                    = aws_s3_bucket.review[each.key].id
        S3ObjectKey                 = "incoming/staging.zip"
        PollForSourceChanges        = "false"
        AllowOverrideForS3ObjectKey = "false"
      }
    }
  }
  stage {
    name = "Review"
    action {
      name          = "IndependentApproval"
      category      = "Approval"
      owner         = "AWS"
      provider      = "Manual"
      version       = "1"
      configuration = { CustomData = "Check version #{SourceVariables.VersionId}, C3, reviewed commit, bundle digest, AMI provenance, recovery drill and stop status. Staging only." }
    }
  }
  stage {
    name = "Record"
    action {
      name            = "RetainReviewedManifest"
      category        = "Deploy"
      owner           = "AWS"
      provider        = "S3"
      version         = "1"
      input_artifacts = ["Manifest"]
      configuration = {
        BucketName = aws_s3_bucket.review[each.key].id
        Extract    = "false"
        ObjectKey  = "approved/#{codepipeline.PipelineExecutionId}.zip"
      }
    }
  }
  depends_on = [
    aws_s3_bucket_versioning.review, aws_s3_bucket_server_side_encryption_configuration.review,
    aws_s3_bucket_policy.review, aws_iam_role_policy.review
  ]
}
