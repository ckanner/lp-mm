terraform {
  required_version = "= 1.17.3"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "= 6.75.0"
    }
  }
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.staging_account_id]

  default_tags {
    tags = {
      Project     = "lpmm"
      Environment = "staging"
      ManagedBy   = "Terraform"
    }
  }
}
