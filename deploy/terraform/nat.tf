# Optional staging egress path. No web/API or database traffic uses this route.
resource "aws_internet_gateway" "nat" {
  count = var.reserve_nat ? 1 : 0

  vpc_id = aws_vpc.staging.id
}

resource "aws_subnet" "nat" {
  count = var.reserve_nat ? 1 : 0

  vpc_id                  = aws_vpc.staging.id
  availability_zone       = var.zones[0]
  cidr_block              = cidrsubnet(var.vpc_cidr, 8, 30)
  map_public_ip_on_launch = false

  tags = { Name = "lpmm-staging-nat" }
}

resource "aws_route_table" "nat" {
  count = var.reserve_nat ? 1 : 0

  vpc_id = aws_vpc.staging.id
}

resource "aws_route_table_association" "nat" {
  count = var.reserve_nat ? 1 : 0

  subnet_id      = aws_subnet.nat[0].id
  route_table_id = aws_route_table.nat[0].id
}

resource "aws_route" "internet" {
  count = var.reserve_nat ? 1 : 0

  route_table_id         = aws_route_table.nat[0].id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.nat[0].id
}

resource "aws_eip" "nat" {
  count = var.reserve_nat ? 1 : 0

  domain = "vpc"
  tags   = { Name = "lpmm-staging-egress" }
}

resource "aws_nat_gateway" "fixed" {
  count = var.reserve_nat ? 1 : 0

  connectivity_type = "public"
  allocation_id     = aws_eip.nat[0].id
  subnet_id         = aws_subnet.nat[0].id

  depends_on = [aws_route.internet, aws_route_table_association.nat]
}

resource "aws_route" "worker" {
  count = var.reserve_nat ? 1 : 0

  route_table_id         = aws_route_table.private["worker"].id
  destination_cidr_block = "0.0.0.0/0"
  nat_gateway_id         = aws_nat_gateway.fixed[0].id
}
