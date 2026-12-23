package infra

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/blockaryan/taskflow/internal/config"
)

var (
	// ErrOllamaCanceled indicates the caller canceled the context before Ollama responded.
	ErrOllamaCanceled = errors.New("ollama request canceled")
	// ErrOllamaUnavailable indicates the local Ollama server could not be reached.
	ErrOllamaUnavailable = errors.New("ollama service unavailable")
	// ErrOllamaTimeout indicates the Ollama request exceeded its deadline.
	ErrOllamaTimeout = errors.New("ollama request timed out")
	// ErrOllamaBadResponse indicates Ollama returned an unexpected status or empty response.
	ErrOllamaBadResponse = errors.New("ollama returned an invalid response")
	// ErrOllamaRequestFailed indicates an unexpected failure building or executing the Ollama request.
	ErrOllamaRequestFailed = errors.New("ollama request failed")
)

// OllamaMessage represents a single chat message in Ollama's /api/chat payload.
type OllamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// OllamaClient defines the interface for interacting with a local Ollama model.
type OllamaClient interface {
	Chat(ctx context.Context, messages []OllamaMessage, jsonSchema json.RawMessage) (string, error)
}

type ollamaChatRequest struct {
	Model    string          `json:"model"`
	Messages []OllamaMessage `json:"messages"`
	Format   json.RawMessage `json:"format,omitempty"`
	Stream   bool            `json:"stream"`
	Options  map[string]any  `json:"options,omitempty"`
}

type ollamaChatResponse struct {
	Message OllamaMessage `json:"message"`
	Error   string        `json:"error,omitempty"`
}

// HTTPOllamaClient calls a local Ollama instance over HTTP (/api/chat).
type HTTPOllamaClient struct {
	baseURL    string
	model      string
	httpClient *http.Client
}

// NewHTTPOllamaClient constructs a reusable client for Ollama's /api/chat API.
func NewHTTPOllamaClient(cfg config.OllamaConfig) *HTTPOllamaClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	return &HTTPOllamaClient{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		model:   cfg.Model,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// Chat sends messages to Ollama's /api/chat endpoint with structured JSON schema output enabled
// and returns the assistant message content string.
func (c *HTTPOllamaClient) Chat(ctx context.Context, messages []OllamaMessage, jsonSchema json.RawMessage) (string, error) {
	reqBody := ollamaChatRequest{
		Model:    c.model,
		Messages: messages,
		Format:   jsonSchema,
		Stream:   false,
		Options: map[string]any{
			"temperature": 0.1,
		},
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("%w: failed to marshal request: %w", ErrOllamaRequestFailed, err)
	}

	endpoint := c.baseURL + "/api/chat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("%w: failed to build request: %w", ErrOllamaRequestFailed, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", classifyOllamaError(ctx, err)
	}
	defer resp.Body.Close()

	// Cap response size to prevent unbounded memory reads from a misbehaving server.
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", fmt.Errorf("%w: %w", ErrOllamaCanceled, err)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("%w: %w", ErrOllamaTimeout, err)
		}
		return "", fmt.Errorf("%w: failed reading response body: %w", ErrOllamaBadResponse, err)
	}

	if resp.StatusCode == http.StatusServiceUnavailable {
		return "", fmt.Errorf("%w: status %d", ErrOllamaUnavailable, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusGatewayTimeout {
		return "", fmt.Errorf("%w: status %d", ErrOllamaTimeout, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%w: status %d", ErrOllamaBadResponse, resp.StatusCode)
	}

	var chatResp ollamaChatResponse
	if err := json.Unmarshal(bodyBytes, &chatResp); err != nil {
		return "", fmt.Errorf("%w: invalid response envelope", ErrOllamaBadResponse)
	}
	if chatResp.Error != "" {
		return "", fmt.Errorf("%w: %s", ErrOllamaBadResponse, chatResp.Error)
	}
	if strings.TrimSpace(chatResp.Message.Content) == "" {
		return "", fmt.Errorf("%w: empty assistant message", ErrOllamaBadResponse)
	}

	return chatResp.Message.Content, nil
}

func classifyOllamaError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%w: %w", ErrOllamaCanceled, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrOllamaTimeout, err)
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: %w", ErrOllamaTimeout, err)
	}

	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &opErr) ||
		errors.As(err, &dnsErr) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %w", ErrOllamaUnavailable, err)
	}

	return fmt.Errorf("%w: %w", ErrOllamaRequestFailed, err)
}
