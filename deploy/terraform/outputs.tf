output "vpc_id" {
  value = aws_vpc.staging.id
}

output "private_subnet_ids" {
  value = { for key, subnet in aws_subnet.private : key => subnet.id }
}

output "security_group_ids" {
  value = { for key, group in aws_security_group.role : key => group.id }
}

output "reserved_ipv4" {
  value     = one(aws_eip.nat[*].public_ip)
  sensitive = true
}
