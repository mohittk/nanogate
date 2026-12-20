package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nanogate/internal/store"
)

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

	routes := NewHandler("http://127.0.0.1:1", "", s).Routes()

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
	var records []store.RequestRecord
	if err := json.Unmarshal(requestsResponse.Body.Bytes(), &records); err != nil {
		t.Fatal(err)
	}
	if requestsResponse.Code != http.StatusOK || len(records) != 2 {
		t.Fatalf("local owner did not get all recent requests: status=%d records=%+v", requestsResponse.Code, records)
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
	NewHandler("http://127.0.0.1:1", "", s).Routes().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("remote request with forwarded loopback IP status = %d, want 401", response.Code)
	}
}
