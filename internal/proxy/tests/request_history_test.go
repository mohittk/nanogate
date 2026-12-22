package proxy_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	proxy "nanogate/internal/proxy"
	"nanogate/internal/store"
)

func TestRequestHistoryPaginationCombinedFiltersAndTaskKeyIsolation(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(t.TempDir() + "/request-history.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const globalKey = "ng-request-history-global"
	globalHash := sha256.Sum256([]byte(globalKey))
	if err := s.AddVirtualKey(ctx, "global", hex.EncodeToString(globalHash[:])); err != nil {
		t.Fatal(err)
	}
	const taskKey = "ng-request-history-task"
	taskHash := sha256.Sum256([]byte(taskKey))
	if err := s.CreateTaskSession(ctx, "task-one", "Task one", hex.EncodeToString(taskHash[:]), 1); err != nil {
		t.Fatal(err)
	}

	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 53; i++ {
		recordHistoryRequest(t, s, "task-one", "gpt-4o-mini", http.StatusOK, "MISS",
			start.Add(12*time.Hour+time.Duration(i)*time.Minute))
	}
	for i := 0; i < 3; i++ {
		recordHistoryRequest(t, s, "other-task", "gpt-4o-mini", http.StatusOK, "MISS",
			start.Add(12*time.Hour+time.Duration(i)*time.Minute))
	}
	recordHistoryRequest(t, s, "task-one", "gpt-4o-mini", http.StatusTooManyRequests, "BLOCKED_BUDGET",
		start.Add(13*time.Hour))
	recordHistoryRequest(t, s, "other-task", "other-model", http.StatusOK, "MISS", start.Add(13*time.Hour))

	routes := proxy.NewHandler("", "", s).Routes()
	defaultPage := getRequestHistoryPage(t, routes, globalKey, url.Values{})
	if len(defaultPage.Requests) != 25 || !defaultPage.HasMore {
		t.Fatalf("unexpected default page size: %+v", defaultPage)
	}

	filters := url.Values{
		"q":            {"gpt-4o"},
		"status":       {"200"},
		"cache_status": {"MISS"},
		"limit":        {"50"},
	}
	first := getRequestHistoryPage(t, routes, globalKey, filters)
	if len(first.Requests) != 50 || !first.HasMore || first.NextCursor == 0 {
		t.Fatalf("unexpected first page: %+v", first)
	}

	recordHistoryRequest(t, s, "task-one", "gpt-4o-mini", http.StatusOK, "MISS", start.Add(14*time.Hour))
	filters.Set("cursor", fmt.Sprint(first.NextCursor))
	second := getRequestHistoryPage(t, routes, globalKey, filters)
	if len(second.Requests) != 6 || second.HasMore {
		t.Fatalf("unexpected second page after a new request arrived: %+v", second)
	}
	seen := make(map[int64]bool, len(first.Requests)+len(second.Requests))
	for _, page := range []store.RequestPage{first, second} {
		for _, record := range page.Requests {
			if seen[record.ID] {
				t.Fatalf("request %d was duplicated across pages", record.ID)
			}
			seen[record.ID] = true
			if record.StatusCode != http.StatusOK || record.CacheStatus != "MISS" ||
				record.Model != "gpt-4o-mini" {
				t.Fatalf("combined filters returned a non-matching row: %+v", record)
			}
		}
	}
	if len(seen) != 56 {
		t.Fatalf("combined pages returned %d unique requests, want 56", len(seen))
	}

	taskFilters := url.Values{
		"q":            {"task-one"},
		"status":       {"200"},
		"cache_status": {"MISS"},
		"limit":        {"100"},
	}
	taskPage := getRequestHistoryPage(t, routes, taskKey, taskFilters)
	if len(taskPage.Requests) != 54 || taskPage.HasMore {
		t.Fatalf("task key did not see its complete matching history: %+v", taskPage)
	}
	for _, record := range taskPage.Requests {
		if record.SessionID != "task-one" {
			t.Fatalf("task key received request from another session: %+v", record)
		}
	}

	taskFilters.Set("q", "other-task")
	emptyTaskPage := getRequestHistoryPage(t, routes, taskKey, taskFilters)
	if len(emptyTaskPage.Requests) != 0 || emptyTaskPage.HasMore {
		t.Fatalf("task key search escaped its session scope: %+v", emptyTaskPage)
	}
}

func TestRequestHistoryRejectsInvalidFilters(t *testing.T) {
	routes := newTestHandler("", "", nil).Routes()
	for _, query := range []string{
		"?limit=101",
		"?status=99",
		"?provider=" + strings.Repeat("x", 65),
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/requests"+query, nil)
		request.RemoteAddr = "127.0.0.1:49100"
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("GET /api/requests%s status = %d, want 400: %s", query, response.Code, response.Body.String())
		}
	}
}

func TestRequestHistoryFiltersByProvider(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(t.TempDir() + "/request-provider.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, provider := range []string{"openai", "claude", "openai"} {
		if err := s.RecordRequest(ctx, store.RequestLog{
			SessionID: "session", Model: "test-model", StatusCode: http.StatusOK,
			Provider: provider, CacheStatus: "MISS",
		}); err != nil {
			t.Fatal(err)
		}
	}
	const key = "provider-filter-key"
	h := newTestHandler("", "", s)
	h.APIKeys = []string{key}
	page := getRequestHistoryPage(t, h.Routes(), key, url.Values{"provider": {"claude"}})
	if len(page.Requests) != 1 || page.Requests[0].Provider != "claude" {
		t.Fatalf("provider filter returned %+v, want only claude", page.Requests)
	}
}

func recordHistoryRequest(t *testing.T, s *store.Store, sessionID, model string, status int, cache string, createdAt time.Time) {
	t.Helper()
	_, err := s.DB.ExecContext(context.Background(),
		`INSERT INTO request_logs(session_id, model, status_code, cache_status, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		sessionID, model, status, cache, createdAt)
	if err != nil {
		t.Fatal(err)
	}
}

func getRequestHistoryPage(t *testing.T, routes http.Handler, key string, filters url.Values) store.RequestPage {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/requests?"+filters.Encode(), nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/requests status = %d, want 200: %s", response.Code, response.Body.String())
	}
	var page store.RequestPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page
}
