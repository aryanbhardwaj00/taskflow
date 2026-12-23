package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/service"
)

// statusClientClosedRequest is the standard non-IANA status code (499) for client-canceled requests.
const statusClientClosedRequest = 499

// SuggestTaskRequest defines the input payload for the AI Task Assistant endpoint.
type SuggestTaskRequest struct {
	Description string `json:"description" binding:"required"`
}

// AIHandler handles HTTP requests for AI-assisted task planning.
type AIHandler struct {
	aiService service.AIService
}

// NewAIHandler constructs a new AIHandler with service dependency injection.
func NewAIHandler(aiService service.AIService) *AIHandler {
	return &AIHandler{
		aiService: aiService,
	}
}

// SuggestTask handles POST /api/v1/ai/suggest-task.
// It returns a validated suggestion only and does not create or persist a task.
func (h *AIHandler) SuggestTask(c *gin.Context) {
	var req SuggestTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "Validation failed: description is required",
		})
		return
	}

	suggestion, err := h.aiService.SuggestTask(c.Request.Context(), req.Description)
	if err != nil {
		logger := infra.LoggerWithContext(c.Request.Context(), slog.Default())

		switch {
		case errors.Is(err, service.ErrInvalidAIInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrInvalidAIInput.Error()})
		case errors.Is(err, service.ErrAIRequestCanceled):
			logger.Info("ai suggestion canceled by client", "error", err)
			c.JSON(statusClientClosedRequest, gin.H{"error": "AI suggestion request was canceled."})
		case errors.Is(err, service.ErrAITimeout):
			logger.Warn("ai suggestion timed out", "error", err)
			c.JSON(http.StatusGatewayTimeout, gin.H{"error": "AI suggestion request timed out. Please try again."})
		case errors.Is(err, service.ErrAIServiceUnavailable):
			logger.Warn("ai service unavailable", "error", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "AI assistant is currently unavailable. Please try again later."})
		case errors.Is(err, service.ErrInvalidAIResponse):
			logger.Warn("ai returned invalid suggestion", "error", err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "AI assistant could not generate a valid task suggestion. Please try again."})
		case errors.Is(err, service.ErrAIUnexpected):
			logger.Error("unexpected ai service error", "error", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate task suggestion"})
		default:
			logger.Error("unexpected ai handler error", "error", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate task suggestion"})
		}
		return
	}

	c.JSON(http.StatusOK, suggestion)
}
