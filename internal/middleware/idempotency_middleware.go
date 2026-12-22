package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/blockaryan/taskflow/internal/infra"
)

const (
	IdempotencyKeyHeader = "Idempotency-Key"
	idempotencyLockValue = "IN_PROGRESS"
	idempotencyLockTTL   = 30 * time.Second
	idempotencyResultTTL = 24 * time.Hour
)

type cachedIdempotentResponse struct {
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
}

type bodyCaptureWriter struct {
	gin.ResponseWriter
	body *bytes.Buffer
}

func (w *bodyCaptureWriter) Write(b []byte) (int, error) {
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *bodyCaptureWriter) WriteString(s string) (int, error) {
	w.body.WriteString(s)
	return w.ResponseWriter.WriteString(s)
}

// IdempotencyMiddleware prevents duplicate mutations on retries when Idempotency-Key is provided.
// Uses a Redis SETNX lock + cached JSON response with fail-open resilience if Redis is unavailable.
func IdempotencyMiddleware(redisClient *infra.RedisClient) gin.HandlerFunc {
	return func(c *gin.Context) {
		rawKey := strings.TrimSpace(c.GetHeader(IdempotencyKeyHeader))
		if rawKey == "" || redisClient == nil || redisClient.Client == nil {
			c.Next()
			return
		}

		ctx := c.Request.Context()
		actor := c.ClientIP()
		if userID, err := GetUserID(c); err == nil {
			actor = userID.String()
		}
		redisKey := fmt.Sprintf("idempotency:%s:%s:%s:%s", actor, c.Request.Method, c.FullPath(), rawKey)

		acquired, err := redisClient.Client.SetNX(ctx, redisKey, idempotencyLockValue, idempotencyLockTTL).Result()
		if err != nil {
			log.Printf("IDEMPOTENCY WARNING: Redis SetNX error (failing open): %v\n", err)
			c.Next()
			return
		}

		if !acquired {
			stored, getErr := redisClient.Client.Get(ctx, redisKey).Result()
			if getErr != nil {
				if !errors.Is(getErr, redis.Nil) {
					log.Printf("IDEMPOTENCY WARNING: Redis Get error (failing open): %v\n", getErr)
				}
				c.Next()
				return
			}

			if stored == idempotencyLockValue {
				c.AbortWithStatusJSON(http.StatusConflict, gin.H{
					"error": "A request with this Idempotency-Key is currently in progress",
				})
				return
			}

			var cached cachedIdempotentResponse
			if unmarshalErr := json.Unmarshal([]byte(stored), &cached); unmarshalErr == nil {
				c.Header("X-Idempotent-Replayed", "true")
				contentType := cached.ContentType
				if contentType == "" {
					contentType = "application/json; charset=utf-8"
				}
				c.Data(cached.StatusCode, contentType, []byte(cached.Body))
				c.Abort()
				return
			}
		}

		capture := &bodyCaptureWriter{
			ResponseWriter: c.Writer,
			body:           &bytes.Buffer{},
		}
		c.Writer = capture

		c.Next()

		status := c.Writer.Status()
		if status >= 500 || c.IsAborted() && status == 0 {
			_ = redisClient.Del(ctx, redisKey)
			return
		}

		payload, marshalErr := json.Marshal(cachedIdempotentResponse{
			StatusCode:  status,
			ContentType: c.Writer.Header().Get("Content-Type"),
			Body:        capture.body.String(),
		})
		if marshalErr != nil {
			_ = redisClient.Del(ctx, redisKey)
			return
		}

		if setErr := redisClient.Set(ctx, redisKey, string(payload), idempotencyResultTTL); setErr != nil {
			log.Printf("IDEMPOTENCY WARNING: failed to cache response: %v\n", setErr)
		}
	}
}
