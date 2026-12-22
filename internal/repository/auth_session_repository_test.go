//go:build integration

package repository_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/repository"
)

func setupIntegrationRedis(t *testing.T) (*infra.RedisClient, *repository.RedisAuthSessionRepository) {
	t.Helper()

	host := os.Getenv("REDIS_HOST")
	if host == "" {
		host = "localhost"
	}
	port := os.Getenv("REDIS_PORT")
	if port == "" {
		port = "6378"
	}

	client, err := infra.NewRedisClient(config.RedisConfig{
		Host:     host,
		Port:     port,
		Password: os.Getenv("REDIS_PASSWORD"),
	})
	require.NoError(t, err, "live Redis must be reachable for integration tests")

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, pattern := range []string{"auth:session:*", "auth:rt:*"} {
			keys, _ := client.Client.Keys(ctx, pattern).Result()
			if len(keys) > 0 {
				_ = client.Client.Del(ctx, keys...).Err()
			}
		}
		client.Close()
	})

	return client, repository.NewRedisAuthSessionRepository(client)
}

func TestRedisAuthSessionRepository_LifecycleAndReuseDetection(t *testing.T) {
	ctx := context.Background()
	redisClient, repo := setupIntegrationRedis(t)

	userID := uuid.New()
	sessionID := uuid.New()
	now := time.Now().UTC()
	rtExp := now.Add(1 * time.Hour)
	sessExp := now.Add(24 * time.Hour)

	hash1 := "hash_token_1_" + uuid.NewString()
	hash2 := "hash_token_2_" + uuid.NewString()
	hash3 := "hash_token_3_" + uuid.NewString()

	require.NoError(t, repo.CreateSession(ctx, userID, sessionID, hash1, now, rtExp, sessExp))

	// Rotation 1 succeeds
	res, err := repo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
		OldTokenHash:    hash1,
		NewTokenHash:    hash2,
		SessionID:       sessionID,
		ExpectedUserID:  userID,
		Now:             now,
		RefreshTokenTTL: 1 * time.Hour,
		MaxRotations:    1000,
	})
	require.NoError(t, err)
	assert.Equal(t, sessionID, res.SessionID)

	// hash1 must remain in Redis as "used" with TTL matching sessExp
	status, err := redisClient.Client.HGet(ctx, repository.RefreshTokenKey(hash1), "status").Result()
	require.NoError(t, err)
	assert.Equal(t, "used", status)

	ttl1, err := redisClient.Client.TTL(ctx, repository.RefreshTokenKey(hash1)).Result()
	require.NoError(t, err)
	assert.Greater(t, ttl1, 23*time.Hour)

	// Replaying hash1 revokes session family
	_, err = repo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
		OldTokenHash:    hash1,
		NewTokenHash:    hash3,
		SessionID:       sessionID,
		ExpectedUserID:  userID,
		Now:             now,
		RefreshTokenTTL: 1 * time.Hour,
		MaxRotations:    1000,
	})
	require.ErrorIs(t, err, repository.ErrRefreshTokenReused)

	// hash2 is now rejected because session is revoked
	_, err = repo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
		OldTokenHash:    hash2,
		NewTokenHash:    hash3,
		SessionID:       sessionID,
		ExpectedUserID:  userID,
		Now:             now,
		RefreshTokenTTL: 1 * time.Hour,
		MaxRotations:    1000,
	})
	require.ErrorIs(t, err, repository.ErrAuthSessionRevoked)
}

func TestRedisAuthSessionRepository_ConcurrentRotationAtomicity(t *testing.T) {
	ctx := context.Background()
	_, repo := setupIntegrationRedis(t)

	userID := uuid.New()
	sessionID := uuid.New()
	now := time.Now().UTC()
	rtExp := now.Add(1 * time.Hour)
	sessExp := now.Add(24 * time.Hour)
	initialHash := "concurrent_hash_" + uuid.NewString()

	require.NoError(t, repo.CreateSession(ctx, userID, sessionID, initialHash, now, rtExp, sessExp))

	const goroutines = 12
	var okCount atomic.Int32
	var startWG sync.WaitGroup
	startWG.Add(1)

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			startWG.Wait()
			_, err := repo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
				OldTokenHash:    initialHash,
				NewTokenHash:    fmt.Sprintf("replacement_%d_%s", idx, uuid.NewString()),
				SessionID:       sessionID,
				ExpectedUserID:  userID,
				Now:             now,
				RefreshTokenTTL: 1 * time.Hour,
				MaxRotations:    1000,
			})
			if err == nil {
				okCount.Add(1)
			}
		}(i)
	}

	startWG.Done()
	wg.Wait()

	assert.Equal(t, int32(1), okCount.Load(), "only one concurrent Lua rotation may succeed")
}

func TestRedisAuthSessionRepository_TTLCleanupAndLogoutSafety(t *testing.T) {
	ctx := context.Background()
	redisClient, repo := setupIntegrationRedis(t)

	userID := uuid.New()
	sessionID := uuid.New()
	now := time.Now().UTC()
	rtExp := now.Add(2 * time.Second)
	sessExp := now.Add(2 * time.Second)
	hash1 := "ttl_hash_1_" + uuid.NewString()
	hash2 := "ttl_hash_2_" + uuid.NewString()

	require.NoError(t, repo.CreateSession(ctx, userID, sessionID, hash1, now, rtExp, sessExp))
	_, err := repo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
		OldTokenHash:    hash1,
		NewTokenHash:    hash2,
		SessionID:       sessionID,
		ExpectedUserID:  userID,
		Now:             now,
		RefreshTokenTTL: 2 * time.Second,
		MaxRotations:    1000,
	})
	require.NoError(t, err)

	// Wait for Redis EXPIREAT to evict session and consumed token history
	require.Eventually(t, func() bool {
		c, err := redisClient.Client.Exists(ctx,
			repository.SessionKey(sessionID),
			repository.RefreshTokenKey(hash1),
			repository.RefreshTokenKey(hash2),
		).Result()
		return err == nil && c == 0
	}, 5*time.Second, 200*time.Millisecond, "session and consumed token records must expire automatically")

	// Logout on expired/missing token must NOT recreate any key
	res, err := repo.RevokeSessionByToken(ctx, hash2, time.Now().UTC())
	require.NoError(t, err)
	assert.True(t, res.NotFound)

	exists, err := redisClient.Client.Exists(ctx, repository.SessionKey(sessionID)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), exists)
}
