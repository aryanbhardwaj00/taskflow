package middleware

import (
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/blockaryan/taskflow/internal/infra"
)

const (
	RequestIDHeader      = "X-Request-ID"
	ContextRequestIDKey  = "requestID"
)

// RequestIDAndLogger attaches a correlation X-Request-ID to the request context
// and emits structured access logs via slog.
func RequestIDAndLogger(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}

	return func(c *gin.Context) {
		reqID := strings.TrimSpace(c.GetHeader(RequestIDHeader))
		if reqID == "" {
			reqID = uuid.NewString()
		}

		c.Set(ContextRequestIDKey, reqID)
		c.Writer.Header().Set(RequestIDHeader, reqID)
		c.Request = c.Request.WithContext(infra.ContextWithRequestID(c.Request.Context(), reqID))

		start := time.Now()
		c.Next()

		if c.Request.URL.Path == "/metrics" {
			return
		}

		path := c.FullPath()
		if path == "" {
			path = c.Request.URL.Path
		}

		logger.Info("http_request",
			"request_id", reqID,
			"method", c.Request.Method,
			"path", path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
		)
	}
}
