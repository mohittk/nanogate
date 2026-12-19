package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	DB *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(16)
	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("configure sqlite: %w", err)
	}
	s := &Store{DB: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

func (s *Store) migrate(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS virtual_keys (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			key_hash TEXT NOT NULL UNIQUE,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS request_logs (
			id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			model TEXT,
			status_code INTEGER,
			provider TEXT,
			cache_status TEXT,
			input_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER DEFAULT 0,
			estimated_cost_usd REAL DEFAULT 0,
			latency_ms INTEGER,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS semantic_cache (
			id INTEGER PRIMARY KEY,
			model TEXT NOT NULL,
			query_hash TEXT NOT NULL,
			request_json TEXT NOT NULL,
			response_json TEXT NOT NULL,
			vector TEXT,
			scope_hash TEXT NOT NULL DEFAULT '',
			ttl_at DATETIME,
			created_at DATETIME NOT NULL,
			UNIQUE(model, query_hash)
		)`,
		`CREATE TABLE IF NOT EXISTS circuit_events (
			id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			similarity REAL,
			message TEXT,
			saved_estimated_usd REAL DEFAULT 0,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS session_budgets (
			session_id TEXT PRIMARY KEY,
			max_budget_usd REAL NOT NULL,
			updated_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_request_logs_created ON request_logs(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_circuit_events_created ON circuit_events(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_semantic_cache_model ON semantic_cache(model)`,
	}
	for _, statement := range statements {
		if _, err := s.DB.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migrate sqlite: %w (statement: %s)", err, statement)
		}
	}
	if err := s.ensureColumn(ctx, "semantic_cache", "scope_hash", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "request_logs", "cost_known", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx,
		`CREATE INDEX IF NOT EXISTS idx_semantic_cache_scope ON semantic_cache(model, scope_hash)`); err != nil {
		return fmt.Errorf("create semantic cache scope index: %w", err)
	}
	return nil
}

func (s *Store) ensureColumn(ctx context.Context, table, column, declaration string) error {
	rows, err := s.DB.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return fmt.Errorf("read %s schema: %w", table, err)
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read %s schema: %w", table, err)
	}
	if _, err := s.DB.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+column+" "+declaration); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}
	return nil
}

func (s *Store) RecordCircuitEvent(ctx context.Context, sessionID string, similarity, saved float64) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO circuit_events(session_id, similarity, message, saved_estimated_usd, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		sessionID, similarity, "agent loop detected", saved, time.Now().UTC())
	return err
}

func (s *Store) RecordRequest(ctx context.Context, args RequestLog) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO request_logs(session_id, model, status_code, provider, cache_status,
		 input_tokens, output_tokens, estimated_cost_usd, latency_ms, created_at, cost_known)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		args.SessionID, args.Model, args.StatusCode, args.Provider, args.CacheStatus,
		args.InputTokens, args.OutputTokens, args.EstimatedCostUSD, args.LatencyMS, time.Now().UTC(), args.CostKnown)
	return err
}

type CacheEntry struct {
	ResponseJSON string
	RequestJSON  string
	Vector       [256]float32
}

func (s *Store) GetExactCache(ctx context.Context, model, queryHash string) (CacheEntry, bool, error) {
	var entry CacheEntry
	var vectorJSON string
	var ttl sql.NullTime
	err := s.DB.QueryRowContext(ctx,
		`SELECT response_json, request_json, vector, ttl_at FROM semantic_cache
		 WHERE model = ? AND query_hash = ?`,
		model, queryHash).Scan(&entry.ResponseJSON, &entry.RequestJSON, &vectorJSON, &ttl)
	if err == sql.ErrNoRows {
		return entry, false, nil
	}
	if err != nil {
		return entry, false, err
	}
	if ttl.Valid && ttl.Time.Before(time.Now().UTC()) {
		_, _ = s.DB.ExecContext(ctx, `DELETE FROM semantic_cache WHERE model = ? AND query_hash = ?`, model, queryHash)
		return entry, false, nil
	}
	if vectorJSON != "" {
		_ = json.Unmarshal([]byte(vectorJSON), &entry.Vector)
	}
	return entry, true, nil
}

func (s *Store) SearchCache(ctx context.Context, model, scopeHash string) ([]CacheEntry, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT response_json, request_json, vector FROM semantic_cache
		 WHERE model = ? AND scope_hash = ? AND (ttl_at IS NULL OR ttl_at > ?)`,
		model, scopeHash, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []CacheEntry
	for rows.Next() {
		var entry CacheEntry
		var vectorJSON string
		if err := rows.Scan(&entry.ResponseJSON, &entry.RequestJSON, &vectorJSON); err != nil {
			return nil, err
		}
		if vectorJSON != "" {
			_ = json.Unmarshal([]byte(vectorJSON), &entry.Vector)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Store) PutCache(ctx context.Context, model, queryHash, scopeHash, requestJSON, responseJSON string, vector [256]float32, ttl time.Duration) error {
	vectorJSON, err := json.Marshal(vector)
	if err != nil {
		return err
	}
	var ttlAt any
	if ttl > 0 {
		ttlAt = time.Now().UTC().Add(ttl)
	}
	_, err = s.DB.ExecContext(ctx,
		`INSERT INTO semantic_cache(model, query_hash, scope_hash, request_json, response_json, vector, ttl_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(model, query_hash) DO UPDATE SET
		 scope_hash=excluded.scope_hash,
		 request_json=excluded.request_json,
		 response_json=excluded.response_json,
		 vector=excluded.vector,
		 ttl_at=excluded.ttl_at,
		 created_at=excluded.created_at`,
		model, queryHash, scopeHash, requestJSON, responseJSON, string(vectorJSON), ttlAt, time.Now().UTC())
	return err
}

type RequestLog struct {
	SessionID        string
	Model            string
	StatusCode       int
	Provider         string
	CacheStatus      string
	InputTokens      int
	OutputTokens     int
	EstimatedCostUSD float64
	LatencyMS        int64
	CostKnown        bool
}

type Stats struct {
	RequestCount      int     `json:"request_count"`
	CircuitEvents     int     `json:"circuit_events"`
	CacheHits         int     `json:"cache_hits"`
	EstimatedSpendUSD float64 `json:"estimated_spend_usd"`
	UnpricedRequests  int     `json:"unpriced_requests"`
	AverageLatencyMS  float64 `json:"average_latency_ms"`
}

type RequestRecord struct {
	ID            int64     `json:"id"`
	SessionID     string    `json:"session_id"`
	Model         string    `json:"model"`
	StatusCode    int       `json:"status_code"`
	Provider      string    `json:"provider"`
	CacheStatus   string    `json:"cache_status"`
	EstimatedCost float64   `json:"estimated_cost_usd"`
	LatencyMS     int64     `json:"latency_ms"`
	CreatedAt     time.Time `json:"created_at"`
}

type CircuitRecord struct {
	ID                int64     `json:"id"`
	SessionID         string    `json:"session_id"`
	Similarity        float64   `json:"similarity"`
	Message           string    `json:"message"`
	SavedEstimatedUSD float64   `json:"saved_estimated_usd"`
	CreatedAt         time.Time `json:"created_at"`
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var stats Stats
	err := s.DB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN cost_known = 1 THEN estimated_cost_usd ELSE 0 END), 0),
		       COALESCE(AVG(latency_ms), 0),
		       COALESCE(SUM(CASE WHEN cache_status LIKE '%HIT%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN cost_known = 0 AND cache_status NOT LIKE '%HIT%' THEN 1 ELSE 0 END), 0)
		FROM request_logs`).Scan(
		&stats.RequestCount,
		&stats.EstimatedSpendUSD,
		&stats.AverageLatencyMS,
		&stats.CacheHits,
		&stats.UnpricedRequests,
	)
	if err != nil {
		return stats, err
	}
	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM circuit_events`).Scan(&stats.CircuitEvents)
	return stats, err
}

func (s *Store) RecentRequests(ctx context.Context, limit int) ([]RequestRecord, error) {
	if limit < 1 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, session_id, COALESCE(model,''), COALESCE(status_code,0),
		       COALESCE(provider,''), COALESCE(cache_status,''),
		       COALESCE(estimated_cost_usd,0), COALESCE(latency_ms,0), created_at
		FROM request_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []RequestRecord
	for rows.Next() {
		var record RequestRecord
		if err := rows.Scan(
			&record.ID, &record.SessionID, &record.Model, &record.StatusCode,
			&record.Provider, &record.CacheStatus, &record.EstimatedCost,
			&record.LatencyMS, &record.CreatedAt,
		); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *Store) RecentCircuitEvents(ctx context.Context, limit int) ([]CircuitRecord, error) {
	if limit < 1 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, session_id, COALESCE(similarity,0),
		       COALESCE(message,''), COALESCE(saved_estimated_usd,0), created_at
		FROM circuit_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []CircuitRecord
	for rows.Next() {
		var record CircuitRecord
		if err := rows.Scan(
			&record.ID, &record.SessionID, &record.Similarity,
			&record.Message, &record.SavedEstimatedUSD, &record.CreatedAt,
		); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *Store) AddVirtualKey(ctx context.Context, name, keyHash string) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO virtual_keys(name, key_hash, created_at) VALUES (?, ?, ?)`,
		name, keyHash, time.Now().UTC())
	return err
}

func (s *Store) HasVirtualKeys(ctx context.Context) (bool, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM virtual_keys`).Scan(&count)
	return count > 0, err
}

func (s *Store) ValidateVirtualKey(ctx context.Context, keyHash string) (bool, error) {
	var exists int
	err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM virtual_keys WHERE key_hash = ? LIMIT 1`, keyHash).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) SessionSpend(ctx context.Context, sessionID string) (float64, error) {
	var spend float64
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(estimated_cost_usd), 0) FROM request_logs
		 WHERE session_id = ? AND cost_known = 1 AND cache_status NOT LIKE '%HIT%'`,
		sessionID).Scan(&spend)
	return spend, err
}

func (s *Store) SessionBudget(ctx context.Context, sessionID string) (float64, bool, error) {
	var cap float64
	err := s.DB.QueryRowContext(ctx,
		`SELECT max_budget_usd FROM session_budgets WHERE session_id = ?`, sessionID).Scan(&cap)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return cap, true, nil
}

func (s *Store) SetSessionBudget(ctx context.Context, sessionID string, cap float64) (float64, error) {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO session_budgets(session_id, max_budget_usd, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
		 max_budget_usd = MIN(session_budgets.max_budget_usd, excluded.max_budget_usd),
		 updated_at = excluded.updated_at`,
		sessionID, cap, time.Now().UTC())
	if err != nil {
		return 0, err
	}
	effective, _, err := s.SessionBudget(ctx, sessionID)
	return effective, err
}
