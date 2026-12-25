# Look up the pre-existing default VPC and its subnets (read-only data sources)
data "aws_vpc" "default" {
  default = true
}

data "aws_subnets" "default" {
  filter {
    name   = "vpc-id"
    values = [data.aws_vpc.default.id]
  }
}

# 1. Public Load Balancer security group (HTTP port 80 from internet)
resource "aws_security_group" "alb" {
  name        = "${var.project_name}-alb-sg"
  description = "TaskFlow ALB public HTTP"
  vpc_id      = data.aws_vpc.default.id

  ingress {
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

# 2. ECS tasks (API + Worker + Migrate): only accepts port 8080 from the ALB
resource "aws_security_group" "app" {
  name        = "${var.project_name}-app-sg"
  description = "TaskFlow ECS tasks (API and Worker)"
  vpc_id      = data.aws_vpc.default.id

  ingress {
    from_port       = 8080
    to_port         = 8080
    protocol        = "tcp"
    security_groups = [aws_security_group.alb.id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

# 3. RDS PostgreSQL: only accepts port 5432 from ECS tasks
resource "aws_security_group" "rds" {
  name        = "${var.project_name}-rds-sg"
  description = "TaskFlow RDS PostgreSQL"
  vpc_id      = data.aws_vpc.default.id

  ingress {
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_security_group.app.id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

# 4. ElastiCache Redis: only accepts port 6379 from ECS tasks
resource "aws_security_group" "redis" {
  name        = "${var.project_name}-redis-sg"
  description = "TaskFlow ElastiCache Redis"
  vpc_id      = data.aws_vpc.default.id

  ingress {
    from_port       = 6379
    to_port         = 6379
    protocol        = "tcp"
    security_groups = [aws_security_group.app.id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

# 5. Amazon MQ RabbitMQ: only accepts AMQPS port 5671 from ECS tasks
resource "aws_security_group" "mq" {
  name        = "${var.project_name}-mq-sg"
  description = "TaskFlow Amazon MQ RabbitMQ"
  vpc_id      = data.aws_vpc.default.id

  ingress {
    from_port       = 5671
    to_port         = 5671
    protocol        = "tcp"
    security_groups = [aws_security_group.app.id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}
