package config

// Config holds environment-driven configuration for the application.

import (
	"errors"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

// Config aggregates all configuration settings for TaskFlow.

type Config struct {
	App      AppConfig
	DB       DBConfig
	Redis    RedisConfig
	RabbitMQ RabbitMQConfig
	Ollama   OllamaConfig
	JWT      JWTConfig
}

type AppConfig struct {
	Env               string
	Port              string
	WorkerMetricsPort string
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
}

type DBConfig struct {
	Host     string
	Port     string
	User     string
	Password string
	Name     string
	SSLMode  string
}

type RedisConfig struct {
	Host     string
	Port     string
	Password string
}

type RabbitMQConfig struct {
	URL           string
	ExchangeName  string
	TaskQueueName string
	UserQueueName string
	MaxRetries    int
}

type OllamaConfig struct {
	BaseURL string
	Model   string
	Timeout time.Duration
}

type JWTConfig struct {
	Secret          string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	SessionTTL      time.Duration
}

func Load() (*Config, error) {
	cfg := loadFromEnv()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadWorker loads environment configuration for the background worker without
// requiring API-only secrets such as JWT_SECRET (principle of least privilege).
func LoadWorker() (*Config, error) {
	cfg := loadFromEnv()
	if err := cfg.ValidateWorker(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadFromEnv() *Config {
	// Attempt to load .env file. If it doesn't exist, log and continue.
	// In production (Docker/Kubernetes/AWS), variables are injected via the container runtime.
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found; using system environment variables")
	}

	return &Config{
		App: AppConfig{
			Env:               getEnv("APP_ENV", "development"),
			Port:              getEnv("HTTP_PORT", "8080"),
			WorkerMetricsPort: getEnv("WORKER_METRICS_PORT", "8081"),
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      45 * time.Second,
			IdleTimeout:       60 * time.Second,
		},
		DB: DBConfig{
			Host:     getEnv("DB_HOST", "localhost"),
			Port:     getEnv("DB_PORT", "5432"),
			User:     getEnv("DB_USER", "postgres"),
			Password: getEnv("DB_PASSWORD", "postgres"),
			Name:     getEnv("DB_NAME", "taskflow_db"),
			SSLMode:  getEnv("DB_SSLMODE", "disable"),
		},
		Redis: RedisConfig{
			Host:     getEnv("REDIS_HOST", "localhost"),
			Port:     getEnv("REDIS_PORT", "6379"),
			Password: getEnv("REDIS_PASSWORD", ""),
		},
		RabbitMQ: RabbitMQConfig{
			URL:           getEnv("RABBITMQ_URL", "amqp://guest:guest@localhost:5672/"),
			ExchangeName:  getEnv("RABBITMQ_EXCHANGE", "taskflow.events"),
			TaskQueueName: getEnv("RABBITMQ_TASK_QUEUE", getEnv("RABBITMQ_QUEUE", "task_events")),
			UserQueueName: getEnv("RABBITMQ_USER_QUEUE", "user_events"),
			MaxRetries:    getEnvAsInt("RABBITMQ_MAX_RETRIES", 3),
		},
		Ollama: OllamaConfig{
			BaseURL: getEnv("OLLAMA_BASE_URL", "http://localhost:11434"),
			Model:   getEnv("OLLAMA_MODEL", "llama3.2:3b"),
			Timeout: getEnvAsDuration("OLLAMA_TIMEOUT", 30*time.Second),
		},
		JWT: JWTConfig{
			Secret:          getEnv("JWT_SECRET", "default_dev_secret_change_in_production"),
			AccessTokenTTL:  getEnvAsDuration("JWT_ACCESS_TOKEN_TTL", 15*time.Minute),
			RefreshTokenTTL: getEnvAsDuration("JWT_REFRESH_TOKEN_TTL", 7*24*time.Hour),
			SessionTTL:      getEnvAsDuration("JWT_SESSION_TTL", 30*24*time.Hour),
		},
	}
}

// ValidateWorker checks configuration required by the background worker process.
func (c *Config) ValidateWorker() error {
	if c.RabbitMQ.URL == "" {
		return errors.New("RABBITMQ_URL must not be empty")
	}
	return nil
}

// Validate checks that critical configuration values meet production requirements.
func (c *Config) Validate() error {
	if c.JWT.AccessTokenTTL <= 0 {
		return errors.New("JWT_ACCESS_TOKEN_TTL must be a positive duration")
	}
	if c.JWT.RefreshTokenTTL <= 0 {
		return errors.New("JWT_REFRESH_TOKEN_TTL must be a positive duration")
	}
	if c.JWT.SessionTTL <= 0 {
		return errors.New("JWT_SESSION_TTL must be a positive duration")
	}
	if c.JWT.RefreshTokenTTL < c.JWT.AccessTokenTTL {
		return errors.New("JWT_REFRESH_TOKEN_TTL must be greater than or equal to JWT_ACCESS_TOKEN_TTL")
	}
	if c.JWT.SessionTTL < c.JWT.RefreshTokenTTL {
		return errors.New("JWT_SESSION_TTL must be greater than or equal to JWT_REFRESH_TOKEN_TTL")
	}
	if c.Ollama.Timeout <= 0 {
		return errors.New("OLLAMA_TIMEOUT must be a positive duration")
	}
	if c.App.Env == "production" {
		if c.JWT.Secret == "default_dev_secret_change_in_production" || len(c.JWT.Secret) < 32 {
			return errors.New("JWT_SECRET must be at least 32 characters in production")
		}
	}
	return nil
}

// Helper: read integer env var with a fallback default.
func getEnvAsInt(key string, defaultVal int) int {
	valStr := getEnv(key, "")
	if valStr == "" {
		return defaultVal
	}
	val, err := strconv.Atoi(valStr)
	if err != nil {
		log.Printf("Warning: invalid integer for %s=%s, falling back to %d\n", key, valStr, defaultVal)
		return defaultVal
	}
	return val
}

// Helper: read duration env var with a fallback default.
// Returns 0 on invalid duration format so Validate() rejects misconfiguration.
func getEnvAsDuration(key string, defaultVal time.Duration) time.Duration {
	valStr := getEnv(key, "")
	if valStr == "" {
		return defaultVal
	}
	val, err := time.ParseDuration(valStr)
	if err != nil {
		log.Printf("Warning: invalid duration for %s=%q: %v\n", key, valStr, err)
		return 0
	}
	return val
}

func getEnv(key, defaultVal string) string {
	if val, exists := os.LookupEnv(key); exists && val != "" {
		return val
	}
	return defaultVal
}
