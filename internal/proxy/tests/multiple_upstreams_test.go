package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	proxy "nanogate/internal/proxy"
	"nanogate/internal/store"
)

func TestChatCompletionRoutesByNamedUpstream(t *testing.T) {
	type observedRequest struct {
		authorization string
		routingHeader string
	}
	var openAICalls, claudeCalls atomic.Int32
	openAIRequests := make(chan observedRequest, 1)
	claudeRequests := make(chan observedRequest, 1)
	makeUpstream := func(calls *atomic.Int32, observed chan<- observedRequest, key string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			observed <- observedRequest{
				authorization: r.Header.Get("Authorization"),
				routingHeader: r.Header.Get("X-NanoGate-Provider"),
			}
			if r.URL.Path != "/v1/chat/completions" {
				t.Errorf("upstream path = %q, want /v1/chat/completions", r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer "+key {
				t.Errorf("upstream Authorization = %q, want provider key", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chat-1","object":"chat.completion","model":"test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
		}))
	}
	openAI := makeUpstream(&openAICalls, openAIRequests, "openai-secret")
	defer openAI.Close()
	claude := makeUpstream(&claudeCalls, claudeRequests, "claude-secret")
	defer claude.Close()

	s, err := store.Open(t.TempDir() + "/multi-upstream.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := newTestHandler("", "", s)
	h.RequireAPIKey = true
	h.APIKeys = []string{"client-key"}
	h.CacheEnabled = false
	h.Upstreams = map[string]proxy.NamedUpstream{
		"openai": {Name: "openai", BaseURL: openAI.URL, APIKey: "openai-secret"},
		"claude": {Name: "claude", BaseURL: claude.URL, APIKey: "claude-secret"},
	}
	h.DefaultUpstream = "openai"
	routes := h.Routes()

	send := func(sessionID, provider string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"`+sessionID+`"}]}`))
		request.Header.Set("Authorization", "Bearer client-key")
		request.Header.Set("X-Session-ID", sessionID)
		if provider != "" {
			request.Header.Set("X-NanoGate-Provider", provider)
		}
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		return response
	}

	if response := send("default-session", ""); response.Code != http.StatusOK {
		t.Fatalf("default upstream response = %d: %s", response.Code, response.Body.String())
	}
	if response := send("claude-session", "claude"); response.Code != http.StatusOK {
		t.Fatalf("selected upstream response = %d: %s", response.Code, response.Body.String())
	}
	if got := <-openAIRequests; got.authorization != "Bearer openai-secret" || got.routingHeader != "" {
		t.Fatalf("default upstream received unexpected headers: %+v", got)
	}
	if got := <-claudeRequests; got.authorization != "Bearer claude-secret" || got.routingHeader != "" {
		t.Fatalf("selected upstream received unexpected headers: %+v", got)
	}

	if response := send("unknown-session", "not-configured"); response.Code != http.StatusBadRequest ||
		!strings.Contains(response.Body.String(), "unknown_provider") {
		t.Fatalf("unknown upstream response = %d: %s", response.Code, response.Body.String())
	}
	if openAICalls.Load() != 1 || claudeCalls.Load() != 1 {
		t.Fatalf("unknown provider was forwarded: openai=%d claude=%d", openAICalls.Load(), claudeCalls.Load())
	}

	page, err := s.RecentRequests(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("logged requests = %d, want 2", len(page))
	}
	providers := map[string]bool{}
	for _, record := range page {
		providers[record.Provider] = true
	}
	if !providers["openai"] || !providers["claude"] {
		t.Fatalf("request history did not use configured names: %+v", providers)
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "openai-secret") || strings.Contains(string(encoded), "claude-secret") {
		t.Fatal("request history exposed an upstream API key")
	}
}

func TestModelsRemainLocalWhenProviderRoutingIsConfigured(t *testing.T) {
	h := newTestHandler("", "", nil)
	h.DefaultModel = "default-model"
	h.Upstreams = map[string]proxy.NamedUpstream{
		"claude": {Name: "claude", BaseURL: "https://api.anthropic.com"},
	}
	h.DefaultUpstream = "claude"
	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("X-NanoGate-Provider", "claude")
	response := httptest.NewRecorder()
	h.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "default-model") {
		t.Fatalf("GET /v1/models response = %d %s", response.Code, response.Body.String())
	}
}
