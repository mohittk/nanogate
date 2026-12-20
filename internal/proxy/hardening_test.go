package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"nanogate/internal/store"
)

func TestBudgetReservationBlocksConcurrentSessionRequest(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		started <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", nil)
	body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"first unique prompt"}]}`
	firstResponse := httptest.NewRecorder()
	firstRequest := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	firstRequest.Header.Set("X-Session-ID", "concurrent-budget")
	firstRequest.Header.Set("X-Max-Budget-USD", "0.1")
	firstDone := make(chan struct{})
	go func() {
		h.Routes().ServeHTTP(firstResponse, firstRequest)
		close(firstDone)
	}()
	<-started

	secondRequest := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"second completely different topic"}]}`))
	secondRequest.Header.Set("X-Session-ID", "concurrent-budget")
	secondRequest.Header.Set("X-Max-Budget-USD", "0.1")
	secondResponse := httptest.NewRecorder()
	h.Routes().ServeHTTP(secondResponse, secondRequest)
	if secondResponse.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent request status = %d, want 429", secondResponse.Code)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls.Load())
	}
	close(release)
	<-firstDone
	if firstResponse.Code != http.StatusOK {
		t.Fatalf("first request status = %d", firstResponse.Code)
	}
}

func TestBudgetedRequestLimitsOutputTokens(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		maxTokens, ok := request["max_tokens"].(float64)
		if !ok || maxTokens < 1 || maxTokens > 4096 {
			t.Fatalf("budget set invalid max_tokens %#v; want a value between 1 and 4096", request["max_tokens"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", nil)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gemma-4-E4B-it","messages":[{"role":"user","content":"bounded request"}]}`))
	request.Header.Set("X-Session-ID", "output-clamp")
	request.Header.Set("X-Max-Budget-USD", "0.05")
	response := httptest.NewRecorder()
	h.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
	}
}

func TestUnknownPricingDoesNotClaimSpendOrAllowBudget(t *testing.T) {
	upstreamCalls := atomic.Int32{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", nil)

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"unlisted-model","messages":[{"role":"user","content":"hello"}]}`))
	request.Header.Set("X-Max-Budget-USD", "1")
	response := httptest.NewRecorder()
	h.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("budget request status = %d, want 422", response.Code)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatal("unknown-priced request reached upstream")
	}
}

func TestStreamingPIIRedactionHandlesPlaceholderSplitAcrossChunks(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(request)
		if strings.Contains(string(encoded), "alice@example.com") {
			t.Fatal("PII reached upstream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"<EMA\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"IL_1>!\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", nil)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"qwen2.5:0.5b","stream":true,"messages":[{"role":"user","content":"send to alice@example.com"}]}`))
	response := httptest.NewRecorder()
	h.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "<EMAIL_1>") {
		t.Fatalf("PII placeholder leaked across chunks: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "alice@example.com!") {
		t.Fatalf("PII was not unmasked across chunks: %s", response.Body.String())
	}
}

func TestCacheIdentityIsTenantScoped(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/tenant-cache.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"tenant-specific"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", s)
	h.APIKeys = []string{"tenant-one-key", "tenant-two-key"}
	body := `{"model":"gpt-4o-mini","temperature":0,"messages":[{"role":"user","content":"what is the answer"}]}`
	for _, key := range h.APIKeys {
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+key)
		response := httptest.NewRecorder()
		h.Routes().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
		}
		if response.Header().Get("X-NanoGate-Cache") == "HIT" {
			t.Fatal("one tenant reused another tenant's cache entry")
		}
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", upstreamCalls.Load())
	}
}

func TestExplicitSessionIDsAreTenantScoped(t *testing.T) {
	first := httptest.NewRequest(http.MethodPost, "/", nil)
	first.RemoteAddr = "127.0.0.1:1234"
	first.Header.Set("Authorization", "Bearer tenant-one")
	first.Header.Set("X-Session-ID", "shared-session")

	second := httptest.NewRequest(http.MethodPost, "/", nil)
	second.RemoteAddr = "127.0.0.1:1234"
	second.Header.Set("Authorization", "Bearer tenant-two")
	second.Header.Set("X-Session-ID", "shared-session")

	if requestSessionID(first) == requestSessionID(second) {
		t.Fatal("same caller-supplied session ID crossed tenant boundary")
	}
}
