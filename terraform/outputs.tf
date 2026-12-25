output "alb_url" {
  description = "Public URL of the TaskFlow Application Load Balancer."
  value       = "http://${aws_lb.api.dns_name}"
}

output "ecr_repository_url" {
  description = "ECR repository URI for pushing the TaskFlow Docker image."
  value       = aws_ecr_repository.taskflow.repository_url
}

output "rds_endpoint" {
  description = "Private RDS PostgreSQL hostname."
  value       = aws_db_instance.postgres.address
}

output "redis_endpoint" {
  description = "Private ElastiCache Redis hostname."
  value       = aws_elasticache_cluster.redis.cache_nodes[0].address
}

output "rabbitmq_endpoint" {
  description = "Private Amazon MQ RabbitMQ AMQPS endpoint."
  value       = aws_mq_broker.rabbitmq.instances[0].endpoints[0]
}

output "app_security_group_id" {
  description = "Security group ID for running the one-shot migrate task."
  value       = aws_security_group.app.id
}

output "default_subnet_id" {
  description = "First default VPC subnet ID for running the one-shot migrate task."
  value       = data.aws_subnets.default.ids[0]
}
