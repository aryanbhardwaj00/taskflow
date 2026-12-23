package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/handler"
	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/middleware"
	"github.com/blockaryan/taskflow/internal/outbox"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
	"github.com/blockaryan/taskflow/internal/service"
)

func main() {
	// 1. Load and validate environment configuration
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v\n", err)
	}

	logger := infra.NewLogger(cfg.App.Env)

	// 2. Initialize PostgreSQL connection pool
	db, err := infra.NewPostgresDB(cfg.DB)
	if err != nil {
		log.Fatalf("Failed to establish database connection: %v\n", err)
	}
	defer db.Close()

	// 3. Initialize Redis client
	redisClient, err := infra.NewRedisClient(cfg.Redis)
	if err != nil {
		log.Fatalf("Failed to establish Redis connection: %v\n", err)
	}
	defer redisClient.Close()

	// 4. Initialize RabbitMQ publisher (fail-open if broker is unavailable; outbox retains pending events)
	var taskPublisher queue.TaskEventPublisher
	var userPublisher queue.UserEventPublisher
	if cfg.RabbitMQ.URL != "" {
		rmqClient, err := queue.NewRabbitMQClient(cfg.RabbitMQ)
		if err != nil {
			logger.Warn("RabbitMQ unavailable on startup; outbox will retain events until broker recovers", "error", err)
		} else {
			taskPublisher = rmqClient
			userPublisher = rmqClient
			defer rmqClient.Close()
		}
	}

	// 5. Initialize Repositories & Transactional Outbox
	txManager := repository.NewPostgresTransactor(db)
	userRepo := repository.NewPostgresUserRepository(db)
	taskRepo := repository.NewPostgresTaskRepository(db)
	auditRepo := repository.NewPostgresAuditRepository(db)
	outboxRepo := repository.NewPostgresOutboxRepository(db)
	authSessionRepo := repository.NewRedisAuthSessionRepository(redisClient)

	// 6. Initialize Services (Business Logic Layer)
	ollamaClient := infra.NewHTTPOllamaClient(cfg.Ollama)
	authService := service.NewAuthService(userRepo, cfg.JWT, authSessionRepo, userPublisher, txManager, outboxRepo)
	taskService := service.NewTaskService(taskRepo, redisClient, taskPublisher, txManager, outboxRepo)
	aiService := service.NewAIService(ollamaClient, cfg.Ollama.Timeout)

	// 7. Start Transactional Outbox Relay in background
	relayCtx, cancelRelay := context.WithCancel(context.Background())
	var relayWG sync.WaitGroup
	if taskPublisher != nil || userPublisher != nil {
		relay := outbox.NewRelay(outboxRepo, taskPublisher, userPublisher, outbox.RelayConfig{}, logger)
		relayWG.Add(1)
		go func() {
			defer relayWG.Done()
			relay.Run(relayCtx)
		}()
	}

	// 8. Initialize Handlers (Presentation Layer)
	healthHandler := handler.NewHealthHandler()
	authHandler := handler.NewAuthHandler(authService)
	taskHandler := handler.NewTaskHandler(taskService)
	auditHandler := handler.NewAuditHandler(auditRepo)
	aiHandler := handler.NewAIHandler(aiService)

	// 9. Set Gin mode based on environment
	if cfg.App.Env == "production" {
		gin.SetMode(gin.ReleaseMode)
	} else {
		gin.SetMode(gin.DebugMode)
	}

	// 10. Initialize Gin router
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(middleware.RequestIDAndLogger(logger))
	router.Use(middleware.PrometheusMetrics())

	// 11. Register Routes
	router.GET("/health", healthHandler.HealthCheck)
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	v1 := router.Group("/api/v1")
	{
		v1.GET("/health", healthHandler.HealthCheck)

		v1.GET("/redis-test", func(c *gin.Context) {
			ctx := c.Request.Context()
			key := "test:greeting"

			if err := redisClient.Set(ctx, key, "Hello from Redis!", 60*time.Second); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to set Redis key", "details": err.Error()})
				return
			}

			val, err := redisClient.Get(ctx, key)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get Redis key", "details": err.Error()})
				return
			}

			c.JSON(http.StatusOK, gin.H{
				"message": "Redis is operational",
				"key":     key,
				"value":   val,
				"ttl":     "60s",
			})
		})

		// Public Auth routes
		auth := v1.Group("/auth")
		auth.Use(middleware.RateLimiter(redisClient, 5, 1*time.Minute))
		{
			auth.POST("/register", authHandler.Register)
			auth.POST("/login", authHandler.Login)
			auth.POST("/refresh", authHandler.Refresh)
			auth.POST("/logout", authHandler.Logout)
		}

		// Protected routes (Require valid JWT)
		protected := v1.Group("")
		protected.Use(middleware.AuthMiddleware(authService))
		protected.Use(middleware.RateLimiter(redisClient, 10, 1*time.Minute))
		{
			protected.GET("/auth/me", authHandler.Me)
			protected.GET("/audit", auditHandler.ListByUser)

			// Task Management routes
			tasks := protected.Group("/tasks")
			{
				tasks.POST("", middleware.IdempotencyMiddleware(redisClient), taskHandler.Create)
				tasks.GET("", taskHandler.List)
				tasks.GET("/:id", taskHandler.Get)
				tasks.GET("/:id/audit", auditHandler.ListByTask)
				tasks.PATCH("/:id/status", taskHandler.UpdateStatus)
				tasks.DELETE("/:id", taskHandler.Delete)
			}

			// AI Assistant routes
			ai := protected.Group("/ai")
			{
				ai.POST("/suggest-task", aiHandler.SuggestTask)
			}

			// Admin-only routes
			admin := protected.Group("/admin")
			admin.Use(middleware.RequireRoles("admin"))
			{
				admin.GET("/stats", func(c *gin.Context) {
					c.JSON(http.StatusOK, gin.H{
						"status":  "success",
						"message": "Welcome to the Admin Portal",
					})
				})
			}
		}
	}

	// 12. Configure http.Server
	serverAddr := fmt.Sprintf(":%s", cfg.App.Port)
	srv := &http.Server{
		Addr:         serverAddr,
		Handler:      router,
		ReadTimeout:  cfg.App.ReadTimeout,
		WriteTimeout: cfg.App.WriteTimeout,
		IdleTimeout:  cfg.App.IdleTimeout,
	}

	// 13. Start server in background
	go func() {
		logger.Info("server listening", "port", cfg.App.Port, "env", cfg.App.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server startup failed: %v\n", err)
		}
	}()

	// 14. Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	sig := <-quit
	logger.Info("received shutdown signal", "signal", sig.String())

	cancelRelay()
	relayWG.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v\n", err)
	}

	logger.Info("server exiting successfully")
}
