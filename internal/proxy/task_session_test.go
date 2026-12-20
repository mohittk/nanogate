package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"nanogate/internal/store"
)

func TestTaskSessionCredentialPinsBudgetAndScopesDashboardData(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/task-session.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	key := "ng-task-session-test-key"
	keyHash := sha256.Sum256([]byte(key))
	if err := s.CreateTaskSession(ctx, "task-one", "Task one", hex.EncodeToString(keyHash[:]), 0.00001); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRequest(ctx, store.RequestLog{
		SessionID: "other-task", StatusCode: http.StatusOK, CacheStatus: "MISS",
		EstimatedCostUSD: 1, CostKnown: true, UsageSource: "provider",
	}); err != nil {
		t.Fatal(err)
	}

	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode upstream request: %v", err)
			return
		}
		if _, ok := payload["max_tokens"]; !ok {
			if _, ok := payload["max_completion_tokens"]; !ok {
				t.Error("session budget did not add an output token limit")
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	routes := NewHandler(upstream.URL, "", s).Routes()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"small task prompt"}]}`))
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("X-Session-ID", "caller-controlled-session")
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("first request status = %d, body=%s", response.Code, response.Body.String())
	}

	largePrompt := strings.Repeat("x", 10000)
	request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"`+largePrompt+`"}]}`))
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("X-Session-ID", "different-caller-session")
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget request status = %d, want 429: %s", response.Code, response.Body.String())
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls.Load())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	var report store.SessionReport
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || report.SessionID != "task-one" ||
		report.RequestCount != 2 || report.BlockedRequests != 1 {
		t.Fatalf("unexpected scoped receipt: status=%d report=%+v", response.Code, report)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	var stats store.Stats
	if err := json.Unmarshal(response.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || stats.RequestCount != 2 || stats.SessionName != "Task one" {
		t.Fatalf("unexpected scoped stats: status=%d stats=%+v", response.Code, stats)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/requests", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	var requestPage store.RequestPage
	if err := json.Unmarshal(response.Body.Bytes(), &requestPage); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(requestPage.Requests) != 2 {
		t.Fatalf("unexpected task-scoped request page: status=%d page=%+v", response.Code, requestPage)
	}
	for _, record := range requestPage.Requests {
		if record.SessionID != "task-one" {
			t.Fatalf("task key received request from another session: %+v", record)
		}
	}

	if found, err := s.EndTaskSession(ctx, "task-one"); err != nil || !found {
		t.Fatalf("end task session found=%v err=%v", found, err)
	}
	request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("ended task key status = %d, want 401", response.Code)
	}
}

func TestUnpricedTaskSessionRequestAppearsInScopedReceipt(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/unpriced-task-session.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	key := "ng-unpriced-task-session-test-key"
	keyHash := sha256.Sum256([]byte(key))
	if err := s.CreateTaskSession(context.Background(), "task-unpriced", "Unpriced model test",
		hex.EncodeToString(keyHash[:]), 0.05); err != nil {
		t.Fatal(err)
	}
	routes := NewHandler("http://127.0.0.1:1", "", s).Routes()

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"YOUR_MODEL_ID","messages":[{"role":"user","content":"Reply with OK"}]}`))
	request.Header.Set("Authorization", "Bearer "+key)
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unpriced request status = %d, want 422: %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	var report store.SessionReport
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || report.RequestCount != 1 || report.BlockedRequests != 1 {
		t.Fatalf("unpriced request missing from scoped receipt: status=%d report=%+v", response.Code, report)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/requests", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	var requestPage store.RequestPage
	if err := json.Unmarshal(response.Body.Bytes(), &requestPage); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(requestPage.Requests) != 1 ||
		requestPage.Requests[0].StatusCode != http.StatusUnprocessableEntity ||
		requestPage.Requests[0].CacheStatus != "BLOCKED_BUDGET_UNPRICED" {
		t.Fatalf("unexpected unpriced request rows: status=%d page=%+v", response.Code, requestPage)
	}
}
