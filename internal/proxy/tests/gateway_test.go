package proxy_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"nanogate/internal/firewall"
	proxy "nanogate/internal/proxy"
	"nanogate/internal/store"
)

func newTestHandler(upstreamBaseURL, upstreamAPIKey string, s *store.Store) *proxy.Handler {
	handler := proxy.NewHandler(upstreamBaseURL, upstreamAPIKey, s)
	handler.RequireAPIKey = false
	return handler
}

func TestModels(t *testing.T) {
	h := newTestHandler("http://127.0.0.1:1", "", nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "nanogate-default") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestModelsUseConfiguredDefaultModelAndDashboardOmitsReplay(t *testing.T) {
	h := newTestHandler("http://127.0.0.1:1", "", nil)
	h.DefaultModel = "gemma-4-E4B-it"
	routes := h.Routes()

	models := httptest.NewRecorder()
	routes.ServeHTTP(models, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if models.Code != http.StatusOK || !strings.Contains(models.Body.String(), "gemma-4-E4B-it") {
		t.Fatalf("models response = %d %s", models.Code, models.Body.String())
	}

	dashboard := httptest.NewRecorder()
	routes.ServeHTTP(dashboard, httptest.NewRequest(http.MethodGet, "/ui", nil))
	if dashboard.Code != http.StatusOK || strings.Contains(dashboard.Body.String(), "Prompt replay") ||
		strings.Contains(dashboard.Body.String(), `data-default-model=`) {
		t.Fatalf("dashboard retained replay UI: %d", dashboard.Code)
	}
}

func TestChatCompletionProxiesRequest(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chat-1","object":"chat.completion","model":"test","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	h := newTestHandler(upstream.URL, "test-key", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "hello") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestChatCompletionReturnsServiceUnavailableWhenUpstreamCannotBeReached(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstreamURL := upstream.URL
	upstream.Close()

	s, err := store.Open(t.TempDir() + "/unavailable-upstream.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := newTestHandler(upstreamURL, "", s)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hello"}]}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "upstream_error") {
		t.Fatalf("response does not identify an upstream error: %s", rec.Body.String())
	}
	requests, err := s.RecentRequests(req.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].StatusCode != http.StatusServiceUnavailable ||
		requests[0].CacheStatus != "SERVICE_UNAVAILABLE" {
		t.Fatalf("unavailable request history = %+v", requests)
	}
}

func TestUpstreamErrorsAreLabeledByStatus(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		cacheStatus string
	}{
		{name: "bad request", status: http.StatusBadRequest, cacheStatus: "BAD_REQUEST"},
		{name: "not found", status: http.StatusNotFound, cacheStatus: "NOT_FOUND"},
		{name: "internal server error", status: http.StatusInternalServerError, cacheStatus: "INTERNAL_SERVER_ERROR"},
		{name: "bad gateway", status: http.StatusBadGateway, cacheStatus: "BAD_GATEWAY"},
		{name: "service unavailable", status: http.StatusServiceUnavailable, cacheStatus: "SERVICE_UNAVAILABLE"},
		{name: "unknown status", status: 599, cacheStatus: "HTTP_599"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, `{"error":{"message":"provider error"}}`)
			}))
			defer upstream.Close()

			s, err := store.Open(t.TempDir() + "/upstream-error.db")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			h := newTestHandler(upstream.URL, "", s)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hello"}]}`))
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, req)

			if rec.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, test.status, rec.Body.String())
			}
			requests, err := s.RecentRequests(req.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(requests) != 1 || requests[0].StatusCode != test.status ||
				requests[0].CacheStatus != test.cacheStatus {
				t.Fatalf("request history = %+v, want result %s", requests, test.cacheStatus)
			}
		})
	}
}

func TestChatCompletionRequiresModel(t *testing.T) {
	h := newTestHandler("http://127.0.0.1:1", "", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestDashboardAndStats(t *testing.T) {
	h := newTestHandler("http://127.0.0.1:1", "", nil)

	dashboardRequest := httptest.NewRequest(http.MethodGet, "/ui", nil)
	dashboardRequest.RemoteAddr = "127.0.0.1:49100"
	dashboardResponse := httptest.NewRecorder()
	h.Routes().ServeHTTP(dashboardResponse, dashboardRequest)
	if dashboardResponse.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200", dashboardResponse.Code)
	}
	if !strings.Contains(dashboardResponse.Body.String(), "NanoGate Dashboard") {
		t.Fatal("dashboard HTML missing")
	}

	statsRequest := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	statsRequest.RemoteAddr = "127.0.0.1:49100"
	statsResponse := httptest.NewRecorder()
	h.Routes().ServeHTTP(statsResponse, statsRequest)
	if statsResponse.Code != http.StatusOK {
		t.Fatalf("stats status = %d, want 200", statsResponse.Code)
	}
}

func TestStoredVirtualKeyProtectsProxyAndDashboardAPI(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/auth.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := "ng-test-virtual-key"
	sum := sha256.Sum256([]byte(key))
	if err := s.AddVirtualKey(context.Background(), "test", hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	h := proxy.NewHandler("http://127.0.0.1:1", "", s)
	routes := h.Routes()

	for _, path := range []string{"/v1/models", "/api/stats"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without key status = %d, want 401", path, rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec = httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s with key status = %d, body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyAlwaysRequiresClientKey(t *testing.T) {
	h := proxy.NewHandler("http://127.0.0.1:1", "", nil)
	routes := h.Routes()

	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("request without any configured keys status = %d, want 401", response.Code)
	}

	h.APIKeys = []string{"setup-client-key"}
	request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer setup-client-key")
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("request with setup client key status = %d, want 200", response.Code)
	}
}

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
	h := newTestHandler(upstream.URL, "", nil)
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
	for _, test := range []struct {
		model string
		field string
	}{
		{model: "gpt-4o-mini", field: "max_tokens"},
		{model: "o1", field: "max_completion_tokens"},
	} {
		t.Run(test.model, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				if request[test.field] != float64(20) {
					t.Fatalf("budget changed client %s limit: %#v", test.field, request[test.field])
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
			}))
			defer upstream.Close()
			h := newTestHandler(upstream.URL, "", nil)
			body := `{"model":"` + test.model + `","` + test.field + `":20,"messages":[{"role":"user","content":"bounded request"}]}`
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			request.Header.Set("X-Session-ID", "output-clamp-"+test.model)
			request.Header.Set("X-Max-Budget-USD", "0.05")
			response := httptest.NewRecorder()
			h.Routes().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestUnknownPricingDoesNotClaimSpendOrAllowBudget(t *testing.T) {
	upstreamCalls := atomic.Int32{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
	}))
	defer upstream.Close()
	h := newTestHandler(upstream.URL, "", nil)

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
	h := newTestHandler(upstream.URL, "", nil)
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
	h := proxy.NewHandler(upstream.URL, "", s)
	h.APIKeys = []string{"tenant-one-key", "tenant-two-key"}
	body := `{"model":"gpt-4o-mini","temperature":0,"messages":[{"role":"user","content":"what is the answer"}]}`
	for _, key := range h.APIKeys {
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("X-Session-ID", "shared-session")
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

func TestLoopBreakerResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat","choices":[]}`))
	}))
	defer upstream.Close()
	h := newTestHandler(upstream.URL, "", nil)
	body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"repeat this failing command"}]}`

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("X-Session-ID", "loop-session")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("message %d status = %d", i+1, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-Session-ID", "loop-session")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "agent_loop_detected") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestBudgetHeaderRejectsRequest(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"chat","choices":[]}`))
	}))
	defer upstream.Close()
	h := newTestHandler(upstream.URL, "", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("X-Session-ID", "budget-session")
	req.Header.Set("X-Max-Budget-USD", "0.0000000001")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "budget_exceeded") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestINRPricingIsConvertedForBudgetAndCostHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":1000}}`))
	}))
	defer upstream.Close()

	h := newTestHandler(upstream.URL, "", nil)
	h.INRPerUSD = 100
	h.Pricing = map[string]firewall.ModelPricing{
		"gemma-4-E4B-it": {Currency: "INR", InputPerMillion: 3, OutputPerMillion: 8},
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gemma-4-E4B-it","messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("X-Session-ID", "inr-pricing-test")
	req.Header.Set("X-Max-Budget-USD", "0.0002")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-NanoGate-Cost-Estimate"); got != "0.000110" {
		t.Fatalf("cost estimate header = %q, want 0.000110 USD", got)
	}
	if got := rec.Header().Get("X-NanoGate-Cost-Currency"); got != "USD" {
		t.Fatalf("cost currency header = %q, want USD", got)
	}
}

func TestStreamingINRCostIsReportedInUSDTrailer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1000}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	h := newTestHandler(upstream.URL, "", nil)
	h.INRPerUSD = 100
	h.Pricing = map[string]firewall.ModelPricing{
		"gemma-4-E4B-it": {Currency: "INR", InputPerMillion: 3, OutputPerMillion: 8},
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gemma-4-E4B-it","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("X-Session-ID", "inr-stream-test")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	result := rec.Result()
	if got := result.Trailer.Get("X-NanoGate-Cost-Estimate"); got != "0.000110" {
		t.Fatalf("stream cost trailer = %q, want 0.000110 USD", got)
	}
	if got := result.Trailer.Get("X-NanoGate-Cost-Currency"); got != "USD" {
		t.Fatalf("stream currency trailer = %q, want USD", got)
	}
}

func TestSessionBudgetContinuesWithoutHeaderAfterRestart(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/budget.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-Session-ID", "persisted-budget")
	req.Header.Set("X-Max-Budget-USD", "0.0001")
	rec := httptest.NewRecorder()
	newTestHandler(upstream.URL, "", s).Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial request status = %d, body=%s", rec.Code, rec.Body.String())
	}

	largeBody := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"` +
		strings.Repeat("x", 10000) + `"}]}`
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(largeBody))
	req.Header.Set("X-Session-ID", "persisted-budget")
	rec = httptest.NewRecorder()
	newTestHandler(upstream.URL, "", s).Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request without budget header status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls)
	}
}

func TestStreamingBudgetStopsSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"" + strings.Repeat("x", 10000) + "\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	h := newTestHandler(upstream.URL, "", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"generate text"}]}`))
	req.Header.Set("X-Session-ID", "stream-budget-session")
	req.Header.Set("X-Max-Budget-USD", "0.001")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "budget_exceeded") {
		t.Fatalf("stream did not report budget exhaustion: %s", rec.Body.String()[:min(rec.Body.Len(), 200)])
	}
}

func TestExactCacheHit(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/cache.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat","choices":[{"index":0,"message":{"role":"assistant","content":"cached answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	h := newTestHandler(upstream.URL, "", s)
	body := `{"model":"gpt-4o-mini","temperature":0,"messages":[{"role":"user","content":"what is nanogate"}]}`
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("X-Session-ID", "cache-session")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d", i+1, rec.Code)
		}
		if i == 1 && rec.Header().Get("X-NanoGate-Cache") != "HIT" {
			t.Fatalf("second request was not cache hit: %s", rec.Body.String())
		}
	}
	if upstreamCalls != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls)
	}
}

func TestSemanticCacheDoesNotCrossOutputSettings(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/cache.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	h := newTestHandler(upstream.URL, "", s)

	for _, limit := range []int{32, 64} {
		body := `{"model":"gpt-4o-mini","temperature":0,"max_tokens":` +
			strconv.Itoa(limit) + `,"messages":[{"role":"user","content":"describe a friendly cat"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("X-Session-ID", "semantic-settings")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-NanoGate-Cache") == "HIT" {
			t.Fatalf("response with max_tokens=%d incorrectly reused cache", limit)
		}
	}
	if upstreamCalls != 2 {
		t.Fatalf("upstream calls = %d, want 2", upstreamCalls)
	}
}

func TestPIINeverReachesUpstreamAndIsUnmasked(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		body := string(bodyBytes)
		if strings.Contains(body, "alice@example.com") {
			t.Fatal("PII email reached upstream")
		}
		if !strings.Contains(body, "<EMAIL_1>") {
			t.Fatalf("upstream did not receive placeholder: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat","choices":[{"index":0,"message":{"role":"assistant","content":"Sent to <EMAIL_1>"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer upstream.Close()

	h := newTestHandler(upstream.URL, "", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"send to alice@example.com"}]}`))
	req.Header.Set("X-Session-ID", "pii-session")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "<EMAIL_1>") {
		t.Fatalf("placeholder leaked to client: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "alice@example.com") {
		t.Fatalf("response was not unmasked: %s", rec.Body.String())
	}
}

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

	routes := proxy.NewHandler(upstream.URL, "", s).Routes()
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
	routes := proxy.NewHandler("http://127.0.0.1:1", "", s).Routes()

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

func TestTaskSessionKeyDoesNotReplaceGeneralGatewayKey(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(t.TempDir() + "/general-key.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const generalKey = "ng-general-client-key"
	generalHash := sha256.Sum256([]byte(generalKey))
	if err := s.AddVirtualKey(ctx, "general-client", hex.EncodeToString(generalHash[:])); err != nil {
		t.Fatal(err)
	}
	const taskKey = "ng-task-client-key"
	taskHash := sha256.Sum256([]byte(taskKey))
	if err := s.CreateTaskSession(ctx, "task-one", "Task one", hex.EncodeToString(taskHash[:]), 0.1); err != nil {
		t.Fatal(err)
	}

	routes := proxy.NewHandler("http://127.0.0.1:1", "", s).Routes()
	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("request without a key status = %d, want 401", response.Code)
	}

	for _, key := range []string{generalKey, taskKey} {
		request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		request.Header.Set("Authorization", "Bearer "+key)
		response = httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("request with active key status = %d, want 200", response.Code)
		}
	}

	if _, err := s.EndTaskSession(ctx, "task-one"); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer "+taskKey)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("ended task key status = %d, want 401", response.Code)
	}
	request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer "+generalKey)
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("general key after task end status = %d, want 200", response.Code)
	}
}

func TestLocalOwnerDashboardUsesGlobalViewWithoutAPIKey(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/dashboard-owner.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	taskKey := "ng-dashboard-task-key"
	keyHash := sha256.Sum256([]byte(taskKey))
	if err := s.CreateTaskSession(context.Background(), "task-one", "Task one",
		hex.EncodeToString(keyHash[:]), 1); err != nil {
		t.Fatal(err)
	}
	for _, sessionID := range []string{"task-one", "regular-session"} {
		if err := s.RecordRequest(context.Background(), store.RequestLog{
			SessionID: sessionID, StatusCode: http.StatusOK, CacheStatus: "MISS",
			CostKnown: true, UsageSource: "provider",
		}); err != nil {
			t.Fatal(err)
		}
	}

	routes := proxy.NewHandler("http://127.0.0.1:1", "", s).Routes()

	statsRequest := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	statsRequest.RemoteAddr = "127.0.0.1:49100"
	statsResponse := httptest.NewRecorder()
	routes.ServeHTTP(statsResponse, statsRequest)
	var stats store.Stats
	if err := json.Unmarshal(statsResponse.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if statsResponse.Code != http.StatusOK || stats.RequestCount != 2 {
		t.Fatalf("local owner did not get global stats: status=%d stats=%+v", statsResponse.Code, stats)
	}

	requestsRequest := httptest.NewRequest(http.MethodGet, "/api/requests", nil)
	requestsRequest.RemoteAddr = "127.0.0.1:49100"
	requestsResponse := httptest.NewRecorder()
	routes.ServeHTTP(requestsResponse, requestsRequest)
	var page store.RequestPage
	if err := json.Unmarshal(requestsResponse.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if requestsResponse.Code != http.StatusOK || len(page.Requests) != 2 {
		t.Fatalf("local owner did not get all requests: status=%d page=%+v", requestsResponse.Code, page)
	}

	dashboardRequest := httptest.NewRequest(http.MethodGet, "/ui", nil)
	dashboardRequest.RemoteAddr = "127.0.0.1:49100"
	dashboardResponse := httptest.NewRecorder()
	routes.ServeHTTP(dashboardResponse, dashboardRequest)
	if dashboardResponse.Code != http.StatusOK ||
		!strings.Contains(dashboardResponse.Body.String(), `data-local-owner="true"`) {
		t.Fatalf("local dashboard did not get owner mode: status=%d", dashboardResponse.Code)
	}
}

func TestRemoteForwardedLoopbackCannotBypassDashboardAuthentication(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/dashboard-remote.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	keyHash := sha256.Sum256([]byte("ng-dashboard-task-key"))
	if err := s.CreateTaskSession(context.Background(), "task-one", "Task one",
		hex.EncodeToString(keyHash[:]), 1); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	request.RemoteAddr = "198.51.100.10:49100"
	request.Header.Set("X-Forwarded-For", "127.0.0.1")
	response := httptest.NewRecorder()
	proxy.NewHandler("http://127.0.0.1:1", "", s).Routes().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("remote request with forwarded loopback IP status = %d, want 401", response.Code)
	}
}
