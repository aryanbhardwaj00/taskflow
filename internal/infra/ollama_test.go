package infra_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/infra"
)

func TestHTTPOllamaClient_Chat(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`)
	messages := []infra.OllamaMessage{{Role: "user", Content: "Prepare release"}}

	t.Run("Success: sends /api/chat payload with stream=false and format schema", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Equal(t, "/api/chat", r.URL.Path)
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

			var req map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "llama3.2:3b", req["model"])
			assert.Equal(t, false, req["stream"])
			assert.NotNil(t, req["format"])

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"{\"title\":\"Prepare release\"}"}}`))
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		content, err := client.Chat(context.Background(), messages, schema)
		require.NoError(t, err)
		assert.JSONEq(t, `{"title":"Prepare release"}`, content)
	})

	t.Run("Failure: non-200 status returns ErrOllamaBadResponse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"model not found"}`))
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaBadResponse)
	})

	t.Run("Failure: empty assistant message returns ErrOllamaBadResponse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"   "}}`))
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaBadResponse)
	})

	t.Run("Failure: slow response returns ErrOllamaTimeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(150 * time.Millisecond)
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"{}"}}`))
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 30 * time.Millisecond,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaTimeout)
	})

	t.Run("Failure: closed server returns ErrOllamaUnavailable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		url := srv.URL
		srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: url,
			Model:   "llama3.2:3b",
			Timeout: 2 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaUnavailable)
	})

	t.Run("Failure: canceled context returns ErrOllamaCanceled", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := client.Chat(ctx, messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaCanceled)
		assert.NotErrorIs(t, err, infra.ErrOllamaUnavailable)
	})

	t.Run("Failure: 503 status returns ErrOllamaUnavailable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaUnavailable)
	})

	t.Run("Failure: 504 status returns ErrOllamaTimeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusGatewayTimeout)
		}))
		defer srv.Close()

		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: srv.URL,
			Model:   "llama3.2:3b",
			Timeout: 5 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaTimeout)
	})

	t.Run("Failure: unsupported URL scheme returns ErrOllamaRequestFailed", func(t *testing.T) {
		client := infra.NewHTTPOllamaClient(config.OllamaConfig{
			BaseURL: "ftp://localhost:11434",
			Model:   "llama3.2:3b",
			Timeout: 2 * time.Second,
		})

		_, err := client.Chat(context.Background(), messages, schema)
		assert.ErrorIs(t, err, infra.ErrOllamaRequestFailed)
		assert.NotErrorIs(t, err, infra.ErrOllamaUnavailable)
	})
}
