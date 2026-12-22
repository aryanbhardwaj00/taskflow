package handler

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/blockaryan/taskflow/internal/middleware"
	"github.com/blockaryan/taskflow/internal/repository"
)

// AuditHandler exposes read-only endpoints for asynchronous task audit trails.
type AuditHandler struct {
	auditRepo repository.AuditRepository
}

// NewAuditHandler constructs a new AuditHandler.
func NewAuditHandler(auditRepo repository.AuditRepository) *AuditHandler {
	return &AuditHandler{auditRepo: auditRepo}
}

// ListByUser handles GET /api/v1/audit?page=1&limit=20
func (h *AuditHandler) ListByUser(c *gin.Context) {
	userID, err := middleware.GetUserID(c)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	page, limit, offset := parseAuditPagination(c)
	logs, err := h.auditRepo.ListByUserID(c.Request.Context(), userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch audit logs"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"audit_logs": logs,
		"count":      len(logs),
		"page":       page,
		"limit":      limit,
	})
}

// ListByTask handles GET /api/v1/tasks/:id/audit?page=1&limit=20
func (h *AuditHandler) ListByTask(c *gin.Context) {
	userID, err := middleware.GetUserID(c)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	taskID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid task ID format"})
		return
	}

	page, limit, offset := parseAuditPagination(c)
	logs, err := h.auditRepo.ListByTaskID(c.Request.Context(), taskID, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch task audit logs"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"task_id":    taskID,
		"audit_logs": logs,
		"count":      len(logs),
		"page":       page,
		"limit":      limit,
	})
}

func parseAuditPagination(c *gin.Context) (page, limit, offset int) {
	page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ = strconv.Atoi(c.DefaultQuery("limit", "20"))
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 50 {
		limit = 20
	}
	offset = (page - 1) * limit
	return page, limit, offset
}
