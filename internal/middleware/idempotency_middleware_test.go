package middleware_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/middleware"
)

func TestIdempotencyMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		_ = rdb.Close()
		mr.Close()
	})
	redisClient := &infra.RedisClient{Client: rdb}

	var handlerCalls atomic.Int32
	userID := uuid.New()

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserIDKey, userID)
		c.Next()
	})
	r.POST("/api/v1/tasks", middleware.IdempotencyMiddleware(redisClient), func(c *gin.Context) {
		n := handlerCalls.Add(1)
		c.JSON(http.StatusCreated, gin.H{"call": n})
	})

	t.Run("Replays cached response for duplicate Idempotency-Key without re-running handler", func(t *testing.T) {
		handlerCalls.Store(0)

		req1 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader([]byte(`{"title":"A"}`)))
		req1.Header.Set(middleware.IdempotencyKeyHeader, "key-123")
		w1 := httptest.NewRecorder()
		r.ServeHTTP(w1, req1)

		assert.Equal(t, http.StatusCreated, w1.Code)
		assert.Empty(t, w1.Header().Get("X-Idempotent-Replayed"))
		assert.Contains(t, w1.Body.String(), `"call":1`)

		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader([]byte(`{"title":"A"}`)))
		req2.Header.Set(middleware.IdempotencyKeyHeader, "key-123")
		w2 := httptest.NewRecorder()
		r.ServeHTTP(w2, req2)

		assert.Equal(t, http.StatusCreated, w2.Code)
		assert.Equal(t, "true", w2.Header().Get("X-Idempotent-Replayed"))
		assert.Equal(t, w1.Body.String(), w2.Body.String())
		assert.Equal(t, int32(1), handlerCalls.Load())
	})

	t.Run("Passes through normally when Idempotency-Key header is omitted", func(t *testing.T) {
		handlerCalls.Store(0)

		for i := 0; i < 2; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader([]byte(`{"title":"B"}`)))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusCreated, w.Code)
		}
		assert.Equal(t, int32(2), handlerCalls.Load())
	})
}
