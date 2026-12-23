# Attach only to the test VM. Caddy handles both simulation sites on 443.
# Each API validates the session. No IPv6 or SSH ingress.
resource "aws_security_group" "edge" {
  name        = "octoport-test-platform-https"
  vpc_id      = data.aws_vpc.test.id
  description = "HTTPS to the password protected test platform only"
  ingress {
    description = "HTTPS and ACME TLS-ALPN-01"
    protocol    = "tcp"
    from_port   = 443
    to_port     = 443
    cidr_blocks = ["0.0.0.0/0"]
  }
  egress = []
  tags   = { Name = "octoport-test-platform-https" }
}
