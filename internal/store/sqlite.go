package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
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
		`CREATE TABLE IF NOT EXISTS task_sessions (
			session_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			virtual_key_id INTEGER NOT NULL UNIQUE REFERENCES virtual_keys(id),
			created_at DATETIME NOT NULL,
			ended_at DATETIME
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
		`CREATE INDEX IF NOT EXISTS idx_request_logs_session_id ON request_logs(session_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_request_logs_status_id ON request_logs(status_code, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_request_logs_cache_id ON request_logs(cache_status, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_request_logs_provider_id ON request_logs(provider, id DESC)`,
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
	if err := s.ensureColumn(ctx, "request_logs", "usage_source", "TEXT NOT NULL DEFAULT 'unknown'"); err != nil {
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
	usageSource := args.UsageSource
	if usageSource == "" {
		usageSource = "unknown"
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO request_logs(session_id, model, status_code, provider, cache_status,
		 input_tokens, output_tokens, estimated_cost_usd, latency_ms, created_at, cost_known, usage_source)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		args.SessionID, args.Model, args.StatusCode, args.Provider, args.CacheStatus,
		args.InputTokens, args.OutputTokens, args.EstimatedCostUSD, args.LatencyMS, time.Now().UTC(), args.CostKnown, usageSource)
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
	UsageSource      string
}

type Stats struct {
	RequestCount       int     `json:"request_count"`
	CircuitEvents      int     `json:"circuit_events"`
	CacheHits          int     `json:"cache_hits"`
	EstimatedSpendUSD  float64 `json:"estimated_spend_usd"`
	UnpricedRequests   int     `json:"unpriced_requests"`
	AverageLatencyMS   float64 `json:"average_latency_ms"`
	SessionName        string  `json:"session_name,omitempty"`
	SessionBudgetUSD   float64 `json:"session_budget_usd,omitempty"`
	RemainingBudgetUSD float64 `json:"remaining_budget_usd,omitempty"`
}

type TaskSession struct {
	ID        string     `json:"session_id"`
	Name      string     `json:"name"`
	BudgetUSD float64    `json:"budget_usd"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

type SessionReport struct {
	SessionID             string     `json:"session_id"`
	Name                  string     `json:"name"`
	Status                string     `json:"status"`
	BudgetUSD             float64    `json:"budget_usd"`
	SpendUSD              float64    `json:"estimated_spend_usd"`
	RemainingUSD          float64    `json:"remaining_budget_usd"`
	RequestCount          int        `json:"request_count"`
	ProviderInputTokens   int        `json:"provider_input_tokens"`
	ProviderOutputTokens  int        `json:"provider_output_tokens"`
	EstimatedInputTokens  int        `json:"estimated_input_tokens"`
	EstimatedOutputTokens int        `json:"estimated_output_tokens"`
	CacheHits             int        `json:"cache_hits"`
	LoopBreakerEvents     int        `json:"loop_breaker_events"`
	UnpricedRequests      int        `json:"unpriced_requests"`
	BlockedRequests       int        `json:"blocked_requests"`
	CreatedAt             time.Time  `json:"created_at"`
	EndedAt               *time.Time `json:"ended_at,omitempty"`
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

type RequestFilters struct {
	Search      string
	StatusCode  *int
	Provider    string
	CacheStatus string
	Cursor      int64
	Limit       int
}

type RequestPage struct {
	Requests   []RequestRecord `json:"requests"`
	HasMore    bool            `json:"has_more"`
	NextCursor int64           `json:"next_cursor,omitempty"`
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
		       COALESCE(SUM(CASE WHEN cost_known = 0 AND cache_status NOT LIKE '%HIT%'
		           AND cache_status NOT LIKE 'BLOCKED_%' THEN 1 ELSE 0 END), 0)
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

func (s *Store) SessionStats(ctx context.Context, sessionID string) (Stats, error) {
	report, err := s.SessionReport(ctx, sessionID)
	if err != nil {
		return Stats{}, err
	}
	return Stats{
		RequestCount:       report.RequestCount,
		CircuitEvents:      report.LoopBreakerEvents,
		CacheHits:          report.CacheHits,
		EstimatedSpendUSD:  report.SpendUSD,
		UnpricedRequests:   report.UnpricedRequests,
		SessionName:        report.Name,
		SessionBudgetUSD:   report.BudgetUSD,
		RemainingBudgetUSD: report.RemainingUSD,
	}, nil
}

func (s *Store) SessionReport(ctx context.Context, sessionID string) (SessionReport, error) {
	var report SessionReport
	var endedAt sql.NullTime
	err := s.DB.QueryRowContext(ctx, `
		SELECT ts.session_id, ts.name, ts.created_at, ts.ended_at, b.max_budget_usd,
		       COUNT(r.id),
		       COALESCE(SUM(CASE WHEN r.cost_known = 1 AND r.cache_status NOT LIKE '%HIT%'
		           THEN r.estimated_cost_usd ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.usage_source = 'provider' THEN r.input_tokens ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.usage_source = 'provider' THEN r.output_tokens ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.usage_source = 'estimated' THEN r.input_tokens ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.usage_source = 'estimated' THEN r.output_tokens ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.cache_status LIKE '%HIT%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.cost_known = 0 AND r.cache_status NOT LIKE '%HIT%'
		           AND r.cache_status NOT LIKE 'BLOCKED_%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN r.cache_status LIKE 'BLOCKED_%'
		           OR r.cache_status = 'BUDGET_EXCEEDED_UPSTREAM' THEN 1 ELSE 0 END), 0)
		FROM task_sessions ts
		JOIN session_budgets b ON b.session_id = ts.session_id
		LEFT JOIN request_logs r ON r.session_id = ts.session_id
		WHERE ts.session_id = ?
		GROUP BY ts.session_id`, sessionID).Scan(
		&report.SessionID, &report.Name, &report.CreatedAt, &endedAt, &report.BudgetUSD,
		&report.RequestCount, &report.SpendUSD,
		&report.ProviderInputTokens, &report.ProviderOutputTokens,
		&report.EstimatedInputTokens, &report.EstimatedOutputTokens,
		&report.CacheHits, &report.UnpricedRequests, &report.BlockedRequests,
	)
	if err == sql.ErrNoRows {
		return report, sql.ErrNoRows
	}
	if err != nil {
		return report, err
	}
	if endedAt.Valid {
		report.EndedAt = &endedAt.Time
		report.Status = "ended"
	} else {
		report.Status = "active"
	}
	report.RemainingUSD = math.Max(0, report.BudgetUSD-report.SpendUSD)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM circuit_events WHERE session_id = ?`, sessionID).Scan(&report.LoopBreakerEvents); err != nil {
		return report, err
	}
	return report, nil
}

func (s *Store) RecentRequests(ctx context.Context, limit int) ([]RequestRecord, error) {
	page, err := s.RequestsPage(ctx, "", RequestFilters{Limit: limit})
	return page.Requests, err
}

func (s *Store) SessionRequests(ctx context.Context, sessionID string, limit int) ([]RequestRecord, error) {
	page, err := s.RequestsPage(ctx, sessionID, RequestFilters{Limit: limit})
	return page.Requests, err
}

func (s *Store) RequestsPage(ctx context.Context, sessionID string, filters RequestFilters) (RequestPage, error) {
	page := RequestPage{Requests: make([]RequestRecord, 0)}
	limit := filters.Limit
	if limit < 1 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if filters.Cursor < 0 {
		return page, fmt.Errorf("request cursor must not be negative")
	}
	query := `
		SELECT id, session_id, COALESCE(model,''), COALESCE(status_code,0),
		       COALESCE(provider,''), COALESCE(cache_status,''),
		       COALESCE(estimated_cost_usd,0), COALESCE(latency_ms,0), created_at
		FROM request_logs`
	conditions := make([]string, 0, 7)
	args := []any{}
	if sessionID != "" {
		conditions = append(conditions, `session_id = ?`)
		args = append(args, sessionID)
	}
	if filters.Cursor > 0 {
		conditions = append(conditions, `id < ?`)
		args = append(args, filters.Cursor)
	}
	if filters.Search != "" {
		conditions = append(conditions, `(instr(lower(COALESCE(session_id,'')), lower(?)) > 0 OR instr(lower(COALESCE(model,'')), lower(?)) > 0)`)
		args = append(args, filters.Search, filters.Search)
	}
	if filters.StatusCode != nil {
		conditions = append(conditions, `status_code = ?`)
		args = append(args, *filters.StatusCode)
	}
	if filters.Provider != "" {
		conditions = append(conditions, `lower(COALESCE(provider,'')) = lower(?)`)
		args = append(args, filters.Provider)
	}
	if filters.CacheStatus != "" {
		conditions = append(conditions, `lower(COALESCE(cache_status,'')) = lower(?)`)
		args = append(args, filters.CacheStatus)
	}
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()

	for rows.Next() {
		var record RequestRecord
		if err := rows.Scan(
			&record.ID, &record.SessionID, &record.Model, &record.StatusCode,
			&record.Provider, &record.CacheStatus, &record.EstimatedCost,
			&record.LatencyMS, &record.CreatedAt,
		); err != nil {
			return page, err
		}
		page.Requests = append(page.Requests, record)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Requests) > limit {
		page.HasMore = true
		page.Requests = page.Requests[:limit]
		page.NextCursor = page.Requests[len(page.Requests)-1].ID
	}
	return page, nil
}

func (s *Store) RecentCircuitEvents(ctx context.Context, limit int) ([]CircuitRecord, error) {
	return s.recentCircuitEvents(ctx, "", limit)
}

func (s *Store) SessionCircuitEvents(ctx context.Context, sessionID string, limit int) ([]CircuitRecord, error) {
	return s.recentCircuitEvents(ctx, sessionID, limit)
}

func (s *Store) recentCircuitEvents(ctx context.Context, sessionID string, limit int) ([]CircuitRecord, error) {
	if limit < 1 {
		limit = 50
	}
	query := `
		SELECT id, session_id, COALESCE(similarity,0),
		       COALESCE(message,''), COALESCE(saved_estimated_usd,0), created_at
		FROM circuit_events`
	args := []any{}
	if sessionID != "" {
		query += ` WHERE session_id = ?`
		args = append(args, sessionID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.QueryContext(ctx, query, args...)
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

func (s *Store) CreateTaskSession(ctx context.Context, sessionID, name, keyHash string, budgetUSD float64) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(name) == "" || strings.TrimSpace(keyHash) == "" {
		return fmt.Errorf("session ID, name, and key hash are required")
	}
	if math.IsNaN(budgetUSD) || math.IsInf(budgetUSD, 0) || budgetUSD <= 0 {
		return fmt.Errorf("session budget must be a positive finite amount")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin task session: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx,
		`INSERT INTO virtual_keys(name, key_hash, created_at) VALUES (?, ?, ?)`,
		"task-session:"+sessionID, keyHash, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("create task session key: %w", err)
	}
	keyID, err := result.LastInsertId()
	if err != nil {
		return fmt.Errorf("read task session key ID: %w", err)
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO task_sessions(session_id, name, virtual_key_id, created_at)
		 VALUES (?, ?, ?, ?)`, sessionID, name, keyID, now); err != nil {
		return fmt.Errorf("create task session: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO session_budgets(session_id, max_budget_usd, updated_at) VALUES (?, ?, ?)`,
		sessionID, budgetUSD, now); err != nil {
		return fmt.Errorf("set task session budget: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit task session: %w", err)
	}
	return nil
}

func (s *Store) TaskSessionByKeyHash(ctx context.Context, keyHash string) (TaskSession, bool, error) {
	var session TaskSession
	var endedAt sql.NullTime
	err := s.DB.QueryRowContext(ctx, `
		SELECT ts.session_id, ts.name, b.max_budget_usd, ts.created_at, ts.ended_at
		FROM task_sessions ts
		JOIN virtual_keys vk ON vk.id = ts.virtual_key_id
		JOIN session_budgets b ON b.session_id = ts.session_id
		WHERE vk.key_hash = ?`, keyHash).Scan(
		&session.ID, &session.Name, &session.BudgetUSD, &session.CreatedAt, &endedAt)
	if err == sql.ErrNoRows {
		return session, false, nil
	}
	if err != nil {
		return session, false, err
	}
	if endedAt.Valid {
		session.EndedAt = &endedAt.Time
		session.Status = "ended"
	} else {
		session.Status = "active"
	}
	return session, true, nil
}

func (s *Store) EndTaskSession(ctx context.Context, sessionID string) (bool, error) {
	result, err := s.DB.ExecContext(ctx,
		`UPDATE task_sessions SET ended_at = ? WHERE session_id = ? AND ended_at IS NULL`,
		time.Now().UTC(), sessionID)
	if err != nil {
		return false, err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if updated > 0 {
		return true, nil
	}
	var exists int
	err = s.DB.QueryRowContext(ctx,
		`SELECT 1 FROM task_sessions WHERE session_id = ?`, sessionID).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) HasActiveVirtualKeys(ctx context.Context) (bool, error) {
	var exists int
	err := s.DB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM virtual_keys vk
			WHERE NOT EXISTS (
				SELECT 1 FROM task_sessions ts
				WHERE ts.virtual_key_id = vk.id AND ts.ended_at IS NOT NULL
			)
		)`).Scan(&exists)
	return exists == 1, err
}

func (s *Store) ValidateVirtualKey(ctx context.Context, keyHash string) (bool, error) {
	var exists int
	err := s.DB.QueryRowContext(ctx, `
		SELECT 1 FROM virtual_keys vk
		WHERE vk.key_hash = ?
		  AND NOT EXISTS (
		    SELECT 1 FROM task_sessions ts
		    WHERE ts.virtual_key_id = vk.id AND ts.ended_at IS NOT NULL
		  )
		LIMIT 1`, keyHash).Scan(&exists)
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
