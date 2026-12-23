package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/config"
)

func TestConfig_Validate_JWT(t *testing.T) {
	baseCfg := func() *config.Config {
		return &config.Config{
			App: config.AppConfig{Env: "development"},
			Ollama: config.OllamaConfig{
				BaseURL: "http://localhost:11434",
				Model:   "llama3.2:3b",
				Timeout: 30 * time.Second,
			},
			JWT: config.JWTConfig{
				Secret:          "test-secret-key-at-least-32-chars!!",
				AccessTokenTTL:  15 * time.Minute,
				RefreshTokenTTL: 7 * 24 * time.Hour,
				SessionTTL:      30 * 24 * time.Hour,
			},
		}
	}

	t.Run("Valid default lifetimes", func(t *testing.T) {
		cfg := baseCfg()
		require.NoError(t, cfg.Validate())
	})

	t.Run("Rejects non-positive access token TTL", func(t *testing.T) {
		cfg := baseCfg()
		cfg.JWT.AccessTokenTTL = 0
		assert.Error(t, cfg.Validate())
	})

	t.Run("Rejects refresh TTL shorter than access TTL", func(t *testing.T) {
		cfg := baseCfg()
		cfg.JWT.AccessTokenTTL = 30 * time.Minute
		cfg.JWT.RefreshTokenTTL = 10 * time.Minute
		assert.Error(t, cfg.Validate())
	})

	t.Run("Rejects session TTL shorter than refresh TTL", func(t *testing.T) {
		cfg := baseCfg()
		cfg.JWT.RefreshTokenTTL = 7 * 24 * time.Hour
		cfg.JWT.SessionTTL = 24 * time.Hour
		assert.Error(t, cfg.Validate())
	})

	t.Run("Enforces production secret length", func(t *testing.T) {
		cfg := baseCfg()
		cfg.App.Env = "production"
		cfg.JWT.Secret = "short"
		assert.Error(t, cfg.Validate())
	})
}

func TestConfig_Load_DefaultsAndOverrides(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("JWT_ACCESS_TOKEN_TTL", "20m")
	t.Setenv("JWT_REFRESH_TOKEN_TTL", "48h")
	t.Setenv("JWT_SESSION_TTL", "240h")

	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, cfg.JWT.AccessTokenTTL)
	assert.Equal(t, 48*time.Hour, cfg.JWT.RefreshTokenTTL)
	assert.Equal(t, 240*time.Hour, cfg.JWT.SessionTTL)

	t.Run("Rejects invalid duration format", func(t *testing.T) {
		t.Setenv("JWT_ACCESS_TOKEN_TTL", "not-a-duration")
		_, err := config.Load()
		assert.Error(t, err)
	})
}

func TestConfig_LoadWorker_AllowsMissingJWTSecretInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_SECRET", "")
	t.Setenv("RABBITMQ_URL", "amqp://guest:guest@rabbitmq:5672/")

	cfg, err := config.LoadWorker()
	require.NoError(t, err)
	assert.Equal(t, "amqp://guest:guest@rabbitmq:5672/", cfg.RabbitMQ.URL)
}
