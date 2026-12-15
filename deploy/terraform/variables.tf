variable "staging_account_id" {
  description = "经 C3 确认的独立非生产工作负载账号，禁止填写管理账号或生产账号。"
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[0-9]{12}$", var.staging_account_id))
    error_message = "请提供十二位非生产账号 ID。"
  }
}

variable "region" {
  description = "已批准的 AWS 区域。"
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.region))
    error_message = "请显式指定有效的 AWS 区域代码。"
  }
}

variable "zones" {
  description = "同一区域内两个不同的标准可用区名称。预留出口位于第一个区。"
  type        = tuple([string, string])
  nullable    = false

  validation {
    condition     = length(distinct(var.zones)) == 2 && alltrue([for az in var.zones : can(regex("^${var.region}[a-z]$", az))])
    error_message = "可用区必须互异并属于目标区域。"
  }
}

variable "vpc_cidr" {
  description = "与拟接入的内部网络不重叠的 RFC 1918 IPv4 /16 网段。"
  type        = string
  nullable    = false

  validation {
    condition = (
      can(regex("^(10[.][0-9]+|172[.](1[6-9]|2[0-9]|3[01])|192[.]168)[.]0[.]0/16$", var.vpc_cidr)) &&
      try("${cidrhost(var.vpc_cidr, 0)}/16" == var.vpc_cidr, false)
    )
    error_message = "请指定规范的私有 IPv4 /16 网段。"
  }
}

variable "reserve_nat" {
  description = "可选的单区公有 NAT 与固定 IPv4。会产生费用，不授予任务访问外部目标的权限。"
  type        = bool
  default     = false
  nullable    = false
}
