package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestOpenAndMigrate(t *testing.T) {
	s, err := Open(t.TempDir() + "/nanogate.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var count int
	err = s.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('virtual_keys','task_sessions','request_logs','semantic_cache','circuit_events','session_budgets')`).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if count != 6 {
		t.Fatalf("table count = %d, want 6", count)
	}
}

func TestStatsAndKeyGenerationRecord(t *testing.T) {
	s, err := Open(t.TempDir() + "/nanogate.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.AddVirtualKey(ctx, "test-key", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRequest(ctx, RequestLog{
		SessionID: "session", Model: "gpt-4o-mini", StatusCode: 200,
		Provider: "mock", CacheStatus: "HIT", EstimatedCostUSD: 0.01,
		CostKnown: true, LatencyMS: 12,
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.RequestCount != 1 || stats.CacheHits != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestRequestsPageFiltersByProvider(t *testing.T) {
	s, err := Open(t.TempDir() + "/provider-filter.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	for _, provider := range []string{"openai", "claude"} {
		if err := s.RecordRequest(ctx, RequestLog{
			SessionID: "session", Model: "test-model", StatusCode: 200,
			Provider: provider, CacheStatus: "MISS",
		}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.RequestsPage(ctx, "", RequestFilters{Provider: "CLAUDE", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Requests) != 1 || page.Requests[0].Provider != "claude" {
		t.Fatalf("provider filter returned %+v, want only claude", page.Requests)
	}
}

func TestHasActiveVirtualKeysIgnoresEndedTaskKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/active-keys.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	hasKeys, err := s.HasActiveVirtualKeys(ctx)
	if err != nil || hasKeys {
		t.Fatalf("empty store has active keys=%v err=%v", hasKeys, err)
	}
	if err := s.CreateTaskSession(ctx, "task-one", "Task one", "task-hash", 0.1); err != nil {
		t.Fatal(err)
	}
	hasKeys, err = s.HasActiveVirtualKeys(ctx)
	if err != nil || !hasKeys {
		t.Fatalf("active task has keys=%v err=%v", hasKeys, err)
	}
	if _, err := s.EndTaskSession(ctx, "task-one"); err != nil {
		t.Fatal(err)
	}
	hasKeys, err = s.HasActiveVirtualKeys(ctx)
	if err != nil || hasKeys {
		t.Fatalf("ended task has active keys=%v err=%v", hasKeys, err)
	}
	if err := s.AddVirtualKey(ctx, "general", "general-hash"); err != nil {
		t.Fatal(err)
	}
	hasKeys, err = s.HasActiveVirtualKeys(ctx)
	if err != nil || !hasKeys {
		t.Fatalf("general key active=%v err=%v", hasKeys, err)
	}
}

func TestSessionSpendOnlyCountsKnownPricedUpstreamRequests(t *testing.T) {
	s, err := Open(t.TempDir() + "/spend.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, row := range []RequestLog{
		{SessionID: "task", StatusCode: 200, CacheStatus: "MISS", EstimatedCostUSD: 0.02, CostKnown: true},
		{SessionID: "task", StatusCode: 200, CacheStatus: "HIT", EstimatedCostUSD: 0, CostKnown: true},
		{SessionID: "task", StatusCode: 200, CacheStatus: "MISS", EstimatedCostUSD: 9, CostKnown: false},
	} {
		if err := s.RecordRequest(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	spend, err := s.SessionSpend(ctx, "task")
	if err != nil {
		t.Fatal(err)
	}
	if spend < 0.019999 || spend > 0.020001 {
		t.Fatalf("session spend = %f, want 0.02", spend)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.UnpricedRequests != 1 || stats.CacheHits != 1 {
		t.Fatalf("unexpected pricing stats: %+v", stats)
	}
}

func TestSessionBudgetPersistsLowestCap(t *testing.T) {
	s, err := Open(t.TempDir() + "/budget.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	for _, cap := range []float64{0.25, 0.5, 0.1} {
		effective, err := s.SetSessionBudget(ctx, "task", cap)
		if err != nil {
			t.Fatal(err)
		}
		if effective != min(cap, 0.25) {
			t.Fatalf("effective cap after setting %v = %v", cap, effective)
		}
	}
	cap, found, err := s.SessionBudget(ctx, "task")
	if err != nil {
		t.Fatal(err)
	}
	if !found || cap != 0.1 {
		t.Fatalf("persisted cap = %v, found=%v; want 0.1", cap, found)
	}
}

func TestTaskSessionLifecycleAndMetadataReport(t *testing.T) {
	s, err := Open(t.TempDir() + "/task-session.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	if err := s.CreateTaskSession(ctx, "task-one", "Fix login flow", "key-hash", 0.1); err != nil {
		t.Fatal(err)
	}
	for _, row := range []RequestLog{
		{SessionID: "task-one", StatusCode: 200, CacheStatus: "MISS", InputTokens: 10, OutputTokens: 3,
			EstimatedCostUSD: 0.02, CostKnown: true, UsageSource: "provider"},
		{SessionID: "task-one", StatusCode: 200, CacheStatus: "MISS", InputTokens: 8, OutputTokens: 2,
			EstimatedCostUSD: 0.01, CostKnown: true, UsageSource: "estimated"},
		{SessionID: "task-one", StatusCode: 200, CacheStatus: "HIT", CostKnown: true, UsageSource: "none"},
		{SessionID: "task-one", StatusCode: 429, CacheStatus: "BLOCKED_BUDGET"},
		{SessionID: "task-one", StatusCode: 200, CacheStatus: "MISS", CostKnown: false},
		{SessionID: "other-task", StatusCode: 200, CacheStatus: "MISS", CostKnown: true, EstimatedCostUSD: 1},
	} {
		if err := s.RecordRequest(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordCircuitEvent(ctx, "task-one", 0.95, 0); err != nil {
		t.Fatal(err)
	}

	session, found, err := s.TaskSessionByKeyHash(ctx, "key-hash")
	if err != nil || !found {
		t.Fatalf("session lookup found=%v err=%v", found, err)
	}
	if session.ID != "task-one" || session.Name != "Fix login flow" || session.BudgetUSD != 0.1 {
		t.Fatalf("unexpected task session: %+v", session)
	}
	valid, err := s.ValidateVirtualKey(ctx, "key-hash")
	if err != nil || !valid {
		t.Fatalf("active task key valid=%v err=%v", valid, err)
	}

	report, err := s.SessionReport(ctx, "task-one")
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "active" || report.RequestCount != 5 || report.CacheHits != 1 ||
		report.LoopBreakerEvents != 1 || report.BlockedRequests != 1 || report.UnpricedRequests != 1 {
		t.Fatalf("unexpected task receipt counts: %+v", report)
	}
	if report.ProviderInputTokens != 10 || report.ProviderOutputTokens != 3 ||
		report.EstimatedInputTokens != 8 || report.EstimatedOutputTokens != 2 {
		t.Fatalf("unexpected token sources: %+v", report)
	}
	if report.SpendUSD < 0.029999 || report.SpendUSD > 0.030001 ||
		report.RemainingUSD < 0.069999 || report.RemainingUSD > 0.070001 {
		t.Fatalf("unexpected budget receipt: %+v", report)
	}
	records, err := s.SessionRequests(ctx, "task-one", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.SessionID != "task-one" {
			t.Fatalf("session request list leaked another session: %+v", record)
		}
	}

	found, err = s.EndTaskSession(ctx, "task-one")
	if err != nil || !found {
		t.Fatalf("end session found=%v err=%v", found, err)
	}
	valid, err = s.ValidateVirtualKey(ctx, "key-hash")
	if err != nil || valid {
		t.Fatalf("ended task key valid=%v err=%v", valid, err)
	}
	report, err = s.SessionReport(ctx, "task-one")
	if err != nil || report.Status != "ended" || report.EndedAt == nil {
		t.Fatalf("ended session report=%+v err=%v", report, err)
	}
	found, err = s.EndTaskSession(ctx, "task-one")
	if err != nil || !found {
		t.Fatalf("idempotent end found=%v err=%v", found, err)
	}
}

func TestOpenAddsHardeningColumnsToExistingDatabase(t *testing.T) {
	path := t.TempDir() + "/existing.db"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE request_logs (
			id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, model TEXT,
			status_code INTEGER, provider TEXT, cache_status TEXT,
			input_tokens INTEGER DEFAULT 0, output_tokens INTEGER DEFAULT 0,
			estimated_cost_usd REAL DEFAULT 0, latency_ms INTEGER, created_at DATETIME NOT NULL
		);
		CREATE TABLE semantic_cache (
			id INTEGER PRIMARY KEY, model TEXT NOT NULL, query_hash TEXT NOT NULL,
			request_json TEXT NOT NULL, response_json TEXT NOT NULL, vector TEXT,
			ttl_at DATETIME, created_at DATETIME NOT NULL, UNIQUE(model, query_hash)
		);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for table, column := range map[string]string{
		"request_logs":   "cost_known",
		"semantic_cache": "scope_hash",
	} {
		rows, err := s.DB.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, dataType string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			found = found || name == column
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("migration did not add %s.%s", table, column)
		}
	}
	rows, err := s.DB.Query("PRAGMA table_info(request_logs)")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		found = found || name == "usage_source"
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("migration did not add request_logs.usage_source")
	}
}
