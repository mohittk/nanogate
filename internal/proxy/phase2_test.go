package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"nanogate/internal/firewall"
	"nanogate/internal/store"
)

func TestLoopBreakerResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat","choices":[]}`))
	}))
	defer upstream.Close()
	h := NewHandler(upstream.URL, "", nil)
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
	h := NewHandler(upstream.URL, "", nil)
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

	h := NewHandler(upstream.URL, "", nil)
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

	h := NewHandler(upstream.URL, "", nil)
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
	NewHandler(upstream.URL, "", s).Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial request status = %d, body=%s", rec.Code, rec.Body.String())
	}

	largeBody := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"` +
		strings.Repeat("x", 10000) + `"}]}`
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(largeBody))
	req.Header.Set("X-Session-ID", "persisted-budget")
	rec = httptest.NewRecorder()
	NewHandler(upstream.URL, "", s).Routes().ServeHTTP(rec, req)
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
	h := NewHandler(upstream.URL, "", nil)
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

	h := NewHandler(upstream.URL, "", s)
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
	h := NewHandler(upstream.URL, "", s)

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

	h := NewHandler(upstream.URL, "", nil)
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
