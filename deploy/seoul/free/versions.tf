terraform {
  required_version = "= 1.17.3"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "= 6.75.0"
    }
  }
  backend "local" {}
}

variable "account_id" {
  type = string
  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "指定经核对的 Octoport 账号。"
  }
}

variable "smtp_egress" {
  type        = bool
  default     = false
  description = "允许节点发起 TCP 465，只在钱包接入发信服务器时另行批准后打开。"
}

provider "aws" {
  region              = "ap-northeast-2"
  profile             = "octoport"
  allowed_account_ids = [var.account_id]
  default_tags {
    tags = {
      Project     = "octoport"
      Environment = "test"
      ManagedBy   = "Terraform"
    }
  }
}
