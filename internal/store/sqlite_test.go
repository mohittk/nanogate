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
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('virtual_keys','request_logs','semantic_cache','circuit_events','session_budgets')`).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("table count = %d, want 5", count)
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
}
