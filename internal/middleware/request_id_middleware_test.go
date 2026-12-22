package middleware_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/middleware"
)

func TestRequestIDAndLogger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	discardLogger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	r := gin.New()
	r.Use(middleware.RequestIDAndLogger(discardLogger))
	r.GET("/ping", func(c *gin.Context) {
		ctxReqID := infra.RequestIDFromContext(c.Request.Context())
		c.String(http.StatusOK, ctxReqID)
	})

	t.Run("Generates X-Request-ID when missing and propagates into context", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		headerID := w.Header().Get(middleware.RequestIDHeader)
		assert.NotEmpty(t, headerID)
		assert.Equal(t, headerID, w.Body.String())
	})

	t.Run("Preserves incoming X-Request-ID header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set(middleware.RequestIDHeader, "trace-corr-123")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "trace-corr-123", w.Header().Get(middleware.RequestIDHeader))
		assert.Equal(t, "trace-corr-123", w.Body.String())
	})
}
