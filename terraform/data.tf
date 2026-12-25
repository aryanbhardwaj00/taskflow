# Auto-generate URL-safe random credentials (no special chars that break DSNs)
resource "random_password" "db" {
  length  = 24
  special = false
}

resource "random_password" "mq" {
  length  = 24
  special = false
}

resource "random_password" "jwt" {
  length  = 48
  special = false
}

# RDS PostgreSQL 16 (private inside VPC)
resource "aws_db_instance" "postgres" {
  identifier              = "${var.project_name}-postgres"
  engine                  = "postgres"
  engine_version          = "16.11"
  instance_class          = var.db_instance_class
  allocated_storage       = 20
  storage_type            = "gp3"
  db_name                 = "taskflow_db"
  username                = "postgres"
  password                = random_password.db.result
  vpc_security_group_ids  = [aws_security_group.rds.id]
  publicly_accessible     = false
  backup_retention_period = 0
  deletion_protection     = false
  skip_final_snapshot     = true
}

# ElastiCache Redis 7
resource "aws_elasticache_cluster" "redis" {
  cluster_id           = "${var.project_name}-redis"
  engine               = "redis"
  engine_version       = "7.0"
  node_type            = var.redis_node_type
  num_cache_nodes      = 1
  parameter_group_name = "default.redis7"
  security_group_ids   = [aws_security_group.redis.id]
}

# Amazon MQ for RabbitMQ 3.13 (private single-instance broker; AMQPS port 5671)
resource "aws_mq_broker" "rabbitmq" {
  broker_name                = "${var.project_name}-rabbitmq"
  engine_type                = "RabbitMQ"
  engine_version             = "3.13"
  host_instance_type         = var.mq_instance_type
  deployment_mode            = "SINGLE_INSTANCE"
  publicly_accessible        = false
  auto_minor_version_upgrade = true
  security_groups            = [aws_security_group.mq.id]
  subnet_ids                 = [data.aws_subnets.default.ids[0]]

  user {
    username = "taskflow"
    password = random_password.mq.result
  }
}

# Secrets Manager (recovery_window_in_days = 0 allows clean terraform destroy)
resource "aws_secretsmanager_secret" "db_password" {
  name                    = "${var.project_name}/db-password"
  recovery_window_in_days = 0
}

resource "aws_secretsmanager_secret_version" "db_password" {
  secret_id     = aws_secretsmanager_secret.db_password.id
  secret_string = random_password.db.result
}

resource "aws_secretsmanager_secret" "jwt_secret" {
  name                    = "${var.project_name}/jwt-secret"
  recovery_window_in_days = 0
}

resource "aws_secretsmanager_secret_version" "jwt_secret" {
  secret_id     = aws_secretsmanager_secret.jwt_secret.id
  secret_string = random_password.jwt.result
}

resource "aws_secretsmanager_secret" "rabbitmq_url" {
  name                    = "${var.project_name}/rabbitmq-url"
  recovery_window_in_days = 0
}

resource "aws_secretsmanager_secret_version" "rabbitmq_url" {
  secret_id = aws_secretsmanager_secret.rabbitmq_url.id
  secret_string = "${replace(
    aws_mq_broker.rabbitmq.instances[0].endpoints[0],
    "amqps://",
    "amqps://taskflow:${random_password.mq.result}@"
  )}/"
}
