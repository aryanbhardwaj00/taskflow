variable "region" {
  description = "AWS region to deploy TaskFlow into (matches the Free Plan allowed region)."
  type        = string
  default     = "ap-southeast-2"
}

variable "project_name" {
  description = "Prefix used for all TaskFlow AWS resource names."
  type        = string
  default     = "taskflow-tf"
}

variable "db_instance_class" {
  description = "RDS PostgreSQL instance size."
  type        = string
  default     = "db.t4g.micro"
}

variable "redis_node_type" {
  description = "ElastiCache Redis node size."
  type        = string
  default     = "cache.t4g.micro"
}

variable "mq_instance_type" {
  description = "Amazon MQ RabbitMQ instance size."
  type        = string
  default     = "mq.m7g.medium"
}

variable "app_desired_count" {
  description = "Number of ECS Fargate tasks for API and Worker. Keep at 0 on first apply until the Docker image is pushed to ECR and migrations are run."
  type        = number
  default     = 0
}
