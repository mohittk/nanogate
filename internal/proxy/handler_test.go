package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nanogate/internal/store"
)

func TestModels(t *testing.T) {
	h := NewHandler("http://127.0.0.1:1", "", nil)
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
	h := NewHandler("http://127.0.0.1:1", "", nil)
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

	h := NewHandler(upstream.URL, "test-key", nil)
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

func TestChatCompletionRequiresModel(t *testing.T) {
	h := NewHandler("http://127.0.0.1:1", "", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestDashboardAndStats(t *testing.T) {
	h := NewHandler("http://127.0.0.1:1", "", nil)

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
	h := NewHandler("http://127.0.0.1:1", "", s)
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
