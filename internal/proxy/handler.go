package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"nanogate/internal/cache"
	"nanogate/internal/firewall"
	"nanogate/internal/store"
	"nanogate/internal/ui"
)

type Handler struct {
	UpstreamBaseURL string
	UpstreamAPIKey  string
	Upstreams       map[string]NamedUpstream
	DefaultUpstream string
	Store           *store.Store
	Client          *http.Client
	LoopDetector    *firewall.LoopDetector
	BudgetTracker   *firewall.BudgetTracker
	Embedder        cache.Embedder
	CacheEnabled    bool
	CacheSimilarity float64
	APIKeys         []string
	RequireAPIKey   bool
	Pricing         map[string]firewall.ModelPricing
	INRPerUSD       float64
	DefaultModel    string
	PIIEnabled      bool
}

type NamedUpstream struct {
	Name    string
	BaseURL string
	APIKey  string
}

type taskSessionContextKey struct{}
type socketPeerContextKey struct{}

func NewHandler(upstreamBaseURL, upstreamAPIKey string, s *store.Store) *Handler {
	return &Handler{
		UpstreamBaseURL: strings.TrimRight(upstreamBaseURL, "/"),
		UpstreamAPIKey:  upstreamAPIKey,
		DefaultUpstream: "default",
		Store:           s,
		Client:          &http.Client{Timeout: 10 * time.Minute},
		LoopDetector:    firewall.NewLoopDetector(60*time.Second, 3, 120*time.Second, 10, 0.92),
		BudgetTracker:   firewall.NewBudgetTracker(),
		Embedder:        cache.LocalHashingEmbedder{},
		CacheEnabled:    true,
		CacheSimilarity: 0.94,
		RequireAPIKey:   true,
		INRPerUSD:       firewall.DefaultINRPerUSD,
		PIIEnabled:      true,
	}
}

func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(captureSocketPeer)
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Get("/healthz", h.health)
	r.Get("/ui", h.dashboard)
	r.Get("/ui/", h.dashboard)
	r.Group(func(protected chi.Router) {
		protected.Use(h.authentication)
		protected.Get("/v1/models", h.models)
		protected.Post("/v1/chat/completions", h.chatCompletions)
	})
	r.Group(func(dashboard chi.Router) {
		dashboard.Use(h.dashboardAuthentication)
		dashboard.Get("/api/stats", h.stats)
		dashboard.Get("/api/requests", h.requests)
		dashboard.Get("/api/circuit-events", h.circuitEvents)
		dashboard.Get("/api/session", h.sessionReport)
	})
	return r
}

func captureSocketPeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), socketPeerContextKey{}, r.RemoteAddr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (h *Handler) authentication(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" && !h.RequireAPIKey {
			next.ServeHTTP(w, r)
			return
		}
		valid, err := h.validAPIKey(r, token)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "could not validate API key")
			return
		}
		if token == "" || !valid {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_api_key", "NanoGate client API key is missing or invalid")
			return
		}
		if h.Store != nil {
			tokenHash := sha256.Sum256([]byte(token))
			session, found, err := h.Store.TaskSessionByKeyHash(r.Context(), fmt.Sprintf("%x", tokenHash))
			if err != nil {
				writeAPIError(w, http.StatusInternalServerError, "server_error", "could not load task session")
				return
			}
			if found {
				if session.EndedAt != nil {
					writeAPIError(w, http.StatusUnauthorized, "invalid_api_key", "NanoGate task session has ended")
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), taskSessionContextKey{}, session))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) dashboardAuthentication(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" && isLocalOwnerRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		valid, err := h.validAPIKey(r, token)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "could not validate API key")
			return
		}
		if token == "" || !valid {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_api_key", "NanoGate client API key is missing or invalid")
			return
		}
		if h.Store != nil {
			tokenHash := sha256.Sum256([]byte(token))
			session, found, err := h.Store.TaskSessionByKeyHash(r.Context(), fmt.Sprintf("%x", tokenHash))
			if err != nil {
				writeAPIError(w, http.StatusInternalServerError, "server_error", "could not load task session")
				return
			}
			if found {
				if session.EndedAt != nil {
					writeAPIError(w, http.StatusUnauthorized, "invalid_api_key", "NanoGate task session has ended")
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), taskSessionContextKey{}, session))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) validAPIKey(r *http.Request, token string) (bool, error) {
	tokenHash := sha256.Sum256([]byte(token))
	valid := false
	for _, key := range h.APIKeys {
		configuredHash := sha256.Sum256([]byte(key))
		if subtle.ConstantTimeCompare(tokenHash[:], configuredHash[:]) == 1 {
			valid = true
		}
	}
	if h.Store != nil {
		storeValid, err := h.Store.ValidateVirtualKey(r.Context(), fmt.Sprintf("%x", tokenHash))
		if err != nil {
			return false, err
		}
		valid = valid || storeValid
	}
	return valid, nil
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	model := h.DefaultModel
	if model == "" {
		model = "nanogate-default"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []map[string]any{
			{"id": model, "object": "model", "created": 0, "owned_by": "nanogate"},
		},
	})
}

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	content, err := ui.Static.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}
	localOwner := "false"
	if isLocalOwnerRequest(r) {
		localOwner = "true"
	}
	content = bytes.Replace(content, []byte(`data-local-owner=""`),
		[]byte(`data-local-owner="`+localOwner+`"`), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	if h.Store == nil {
		writeJSON(w, http.StatusOK, store.Stats{})
		return
	}
	var stats store.Stats
	var err error
	if session, scoped := taskSessionFromRequest(r); scoped {
		stats, err = h.Store.SessionStats(r.Context(), session.ID)
	} else {
		stats, err = h.Store.Stats(r.Context())
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "could not read stats")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (h *Handler) requests(w http.ResponseWriter, r *http.Request) {
	filters, err := parseRequestFilters(r.URL.Query())
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusOK, store.RequestPage{Requests: []store.RequestRecord{}})
		return
	}
	sessionID := ""
	if session, scoped := taskSessionFromRequest(r); scoped {
		sessionID = session.ID
	}
	page, err := h.Store.RequestsPage(r.Context(), sessionID, filters)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "could not read requests")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) circuitEvents(w http.ResponseWriter, r *http.Request) {
	if h.Store == nil {
		writeJSON(w, http.StatusOK, []store.CircuitRecord{})
		return
	}
	var records []store.CircuitRecord
	var err error
	if session, scoped := taskSessionFromRequest(r); scoped {
		records, err = h.Store.SessionCircuitEvents(r.Context(), session.ID, 50)
	} else {
		records, err = h.Store.RecentCircuitEvents(r.Context(), 50)
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "could not read circuit events")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

func (h *Handler) sessionReport(w http.ResponseWriter, r *http.Request) {
	if h.Store == nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "task session report is unavailable")
		return
	}
	session, scoped := taskSessionFromRequest(r)
	if !scoped {
		writeAPIError(w, http.StatusNotFound, "not_found", "task session report is unavailable")
		return
	}
	report, err := h.Store.SessionReport(r.Context(), session.ID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "could not read task session report")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	upstream, ok := h.selectUpstream(r.Header.Get("X-NanoGate-Provider"))
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "unknown_provider", "unknown provider name")
		return
	}
	providerName := upstream.Name
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not read request")
		return
	}
	var req ChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON")
		return
	}
	if req.Model == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "model is required")
		return
	}
	req.Raw = body
	sessionID := sessionIDForRequest(r)
	if h.Store != nil {
		persistedSpend, spendErr := h.Store.SessionSpend(r.Context(), sessionID)
		if spendErr != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "could not load session spend")
			return
		}
		h.BudgetTracker.SeedSpend(sessionID, persistedSpend)
		persistedCap, hasCap, capErr := h.Store.SessionBudget(r.Context(), sessionID)
		if capErr != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "could not load session budget")
			return
		}
		if hasCap {
			h.BudgetTracker.SetLimit(sessionID, persistedCap)
		}
	}

	redactPII := h.PIIEnabled
	if value := r.Header.Get("X-PII-Redact"); value != "" {
		redactPII, err = strconv.ParseBool(value)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "X-PII-Redact must be true or false")
			return
		}
	}
	redactor := firewall.NewPIIRedactor(redactPII)
	originalTail := tailMessage(req.Messages)
	redactedBody, marshalErr := redactRequestBody(body, redactor)
	if marshalErr != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not normalize request")
		return
	}
	body = redactedBody
	if err := json.Unmarshal(body, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not normalize request")
		return
	}

	tripped, similarity := h.LoopDetector.Check(sessionID, originalTail)
	if tripped {
		if h.Store != nil {
			if err := h.Store.RecordCircuitEvent(r.Context(), sessionID, similarity, 0); err != nil {
				slog.Error("record circuit event", "error", err)
			}
		}
		h.recordRequest(r.Context(), store.RequestLog{
			SessionID: sessionID, Model: req.Model, StatusCode: http.StatusTooManyRequests,
			Provider: providerName, CacheStatus: "BLOCKED_LOOP",
			LatencyMS: time.Since(start).Milliseconds(), UsageSource: "none",
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":                "agent_loop_detected",
				"message":             "NanoGate tripped circuit breaker: identical/similar prompt repeated 3 times in 60s.",
				"saved_estimated_usd": 0,
			},
		})
		return
	}

	budgetHeader := r.Header.Get("X-Max-Budget-USD")
	var budgetCap float64
	var reservation *firewall.BudgetReservation
	defer func() {
		if reservation != nil {
			h.BudgetTracker.Release(reservation)
		}
	}()
	if budgetHeader != "" {
		requestedCap, parseErr := strconv.ParseFloat(budgetHeader, 64)
		if parseErr != nil || math.IsNaN(requestedCap) || math.IsInf(requestedCap, 0) || requestedCap <= 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "X-Max-Budget-USD must be a positive number")
			return
		}
		if h.Store != nil {
			requestedCap, err = h.Store.SetSessionBudget(r.Context(), sessionID, requestedCap)
			if err != nil {
				writeAPIError(w, http.StatusInternalServerError, "server_error", "could not save session budget")
				return
			}
		}
		budgetCap = h.BudgetTracker.SetLimit(sessionID, requestedCap)
	}
	if budgetCap == 0 {
		budgetCap = h.BudgetTracker.Limit(sessionID)
	}
	inputTokens := firewall.EstimateInputTokens(body)
	inputCost, pricingKnown := h.estimateCost(req.Model, inputTokens, 0)
	recordBudgetBlocked := func(cacheStatus string, statusCode, tokens int) {
		h.recordRequest(r.Context(), store.RequestLog{
			SessionID: sessionID, Model: req.Model, StatusCode: statusCode,
			Provider: providerName, CacheStatus: cacheStatus,
			InputTokens: tokens, LatencyMS: time.Since(start).Milliseconds(),
			UsageSource: "estimated",
		})
	}
	if budgetCap > 0 {
		pricing, known := h.lookupPricing(req.Model)
		if !known {
			recordBudgetBlocked("BLOCKED_BUDGET_UNPRICED", http.StatusUnprocessableEntity, inputTokens)
			writeAPIError(w, http.StatusUnprocessableEntity, "pricing_unavailable",
				"cannot enforce X-Max-Budget-USD because NanoGate has no pricing for this model")
			return
		}
		var available float64
		reservation, available, _ = h.BudgetTracker.ReserveRemaining(sessionID, budgetCap)
		if reservation == nil || available <= inputCost {
			recordBudgetBlocked("BLOCKED_BUDGET", http.StatusTooManyRequests, inputTokens)
			writeBudgetExceeded(w)
			return
		}
		const maxBudgetedOutputTokens = 4096
		maxOutputTokens := maxBudgetedOutputTokens
		if pricing.OutputPerMillionUSD > 0 {
			affordableTokens := (available - inputCost) * 1_000_000 / pricing.OutputPerMillionUSD
			if affordableTokens < float64(maxOutputTokens) {
				maxOutputTokens = int(affordableTokens)
			}
		}
		if maxOutputTokens < 1 {
			h.BudgetTracker.Release(reservation)
			recordBudgetBlocked("BLOCKED_BUDGET", http.StatusTooManyRequests, inputTokens)
			writeBudgetExceeded(w)
			return
		}
		body, err = applyOutputTokenLimit(body, maxOutputTokens, req.Model)
		if err != nil {
			h.BudgetTracker.Release(reservation)
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not apply budget output limit")
			return
		}
		if err := json.Unmarshal(body, &req); err != nil {
			h.BudgetTracker.Release(reservation)
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not normalize budget-limited request")
			return
		}
		inputTokens = firewall.EstimateInputTokens(body)
		inputCost, pricingKnown = h.estimateCost(req.Model, inputTokens, 0)
		if inputCost >= available {
			h.BudgetTracker.Release(reservation)
			recordBudgetBlocked("BLOCKED_BUDGET", http.StatusTooManyRequests, inputTokens)
			writeBudgetExceeded(w)
			return
		}
	}

	cacheControl := r.Header.Get("X-Cache-Control")
	if cacheControl != "" && cacheControl != "default" && cacheControl != "bypass" && cacheControl != "force-refresh" {
		if reservation != nil {
			h.BudgetTracker.Release(reservation)
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "X-Cache-Control must be default, bypass, or force-refresh")
		return
	}
	cacheCandidate := h.CacheEnabled && req.Temperature == 0 && cacheControl != "bypass"
	cacheEligible := false
	var cacheIdentity cache.RequestIdentity
	var cacheQueryVector [256]float32
	if cacheCandidate {
		cacheIdentity, err = cache.IdentifyRequest(req.Model,
			upstream.Name+":"+upstream.BaseURL, cacheNamespace(r, redactPII), body)
		if err != nil {
			if reservation != nil {
				h.BudgetTracker.Release(reservation)
			}
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "could not create cache identity")
			return
		}
		cacheEligible = cacheIdentity.CacheEligible
		if cacheEligible && cacheIdentity.SemanticEligible {
			cacheQueryVector, _ = h.Embedder.Embed(cacheIdentity.QueryText)
		}
	}
	cacheLookupAllowed := cacheEligible && cacheControl != "force-refresh"
	if cacheLookupAllowed {
		if h.Store != nil {
			if entry, found, lookupErr := h.Store.GetExactCache(r.Context(), req.Model, cacheIdentity.ExactHash); lookupErr != nil {
				if reservation != nil {
					h.BudgetTracker.Release(reservation)
				}
				writeAPIError(w, http.StatusInternalServerError, "server_error", "cache lookup failed")
				return
			} else if found {
				h.serveCacheHit(w, entry, redactor, req.Stream, req.Model)
				if reservation != nil {
					h.BudgetTracker.Release(reservation)
				}
				if err := h.Store.RecordRequest(r.Context(), store.RequestLog{
					SessionID: sessionID, Model: req.Model, StatusCode: http.StatusOK,
					Provider: providerName, CacheStatus: "HIT", CostKnown: pricingKnown,
					UsageSource: "none",
					LatencyMS:   time.Since(start).Milliseconds(),
				}); err != nil {
					slog.Error("record cache-hit request", "error", err)
				}
				return
			}

			if cacheIdentity.SemanticEligible {
				entries, searchErr := h.Store.SearchCache(r.Context(), req.Model, cacheIdentity.ScopeHash)
				if searchErr != nil {
					if reservation != nil {
						h.BudgetTracker.Release(reservation)
					}
					writeAPIError(w, http.StatusInternalServerError, "server_error", "semantic cache lookup failed")
					return
				}
				var best store.CacheEntry
				var bestSimilarity float64
				for _, entry := range entries {
					similarity := cache.Cosine(cacheQueryVector, entry.Vector)
					if similarity > bestSimilarity {
						best = entry
						bestSimilarity = similarity
					}
				}
				if bestSimilarity >= h.CacheSimilarity {
					h.serveCacheHit(w, best, redactor, req.Stream, req.Model)
					if reservation != nil {
						h.BudgetTracker.Release(reservation)
					}
					if err := h.Store.RecordRequest(r.Context(), store.RequestLog{
						SessionID: sessionID, Model: req.Model, StatusCode: http.StatusOK,
						Provider: providerName, CacheStatus: "SEMANTIC_HIT", CostKnown: pricingKnown,
						UsageSource: "none",
						LatencyMS:   time.Since(start).Milliseconds(),
					}); err != nil {
						slog.Error("record semantic cache-hit request", "error", err)
					}
					return
				}
			}
		}
	}

	var estimatedCost float64
	var promptTokens, completionTokens int
	costKnown := pricingKnown
	usageSource := "estimated"
	requestCacheStatus := "MISS"
	upstreamURL := upstream.BaseURL + "/v1/chat/completions"
	upstreamContext, cancelUpstream := context.WithCancel(r.Context())
	defer cancelUpstream()
	outReq, err := http.NewRequestWithContext(upstreamContext, http.MethodPost, upstreamURL, bytes.NewReader(body))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "could not create upstream request")
		return
	}
	copyHeaders(outReq.Header, r.Header)
	outReq.Header.Set("Content-Type", "application/json")
	if upstream.APIKey != "" {
		outReq.Header.Set("Authorization", "Bearer "+upstream.APIKey)
	}

	resp, err := h.Client.Do(outReq)
	if err != nil {
		if reservation != nil {
			_, reservedAmount := h.BudgetTracker.FinishReserved(reservation)
			reservation = nil
			estimatedCost = reservedAmount
			costKnown = pricingKnown
		}
		h.recordRequest(r.Context(), store.RequestLog{
			SessionID: sessionID, Model: req.Model, StatusCode: http.StatusServiceUnavailable,
			Provider: providerName, CacheStatus: resultForHTTPStatus(http.StatusServiceUnavailable),
			InputTokens: inputTokens, EstimatedCostUSD: estimatedCost,
			CostKnown: costKnown, UsageSource: "estimated", LatencyMS: time.Since(start).Milliseconds(),
		})
		writeAPIError(w, http.StatusServiceUnavailable, "upstream_error", err.Error())
		return
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)

	status := resp.StatusCode
	if status >= http.StatusBadRequest {
		requestCacheStatus = resultForHTTPStatus(status)
	}
	if req.Stream && resp.StatusCode == http.StatusOK {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Del("Content-Length")
		if !pricingKnown {
			w.Header().Set("X-NanoGate-Cost-Estimate", "unavailable")
		} else {
			w.Header().Add("Trailer", "X-NanoGate-Cost-Estimate")
			w.Header().Add("Trailer", "X-NanoGate-Cost-Currency")
		}
		w.WriteHeader(status)
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "streaming not supported")
			return
		}
		streamResult := h.relaySSE(w, flusher, resp.Body, cancelUpstream, sessionID, req.Model,
			reservation, inputTokens, pricingKnown, redactor, cacheEligible, cacheIdentity, cacheQueryVector)
		estimatedCost = streamResult.cost
		promptTokens = streamResult.promptTokens
		completionTokens = streamResult.completionTokens
		costKnown = streamResult.costKnown
		usageSource = streamResult.usageSource
		if streamResult.budgetExceeded {
			requestCacheStatus = "BLOCKED_BUDGET_STREAM"
		}
		setCostEstimateHeaders(w.Header(), estimatedCost, costKnown)
	} else {
		responseBody, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			if reservation != nil {
				_, estimatedCost = h.BudgetTracker.FinishReserved(reservation)
				reservation = nil
				costKnown = pricingKnown
			}
			h.recordRequest(r.Context(), store.RequestLog{
				SessionID: sessionID, Model: req.Model, StatusCode: http.StatusBadGateway,
				Provider: providerName, CacheStatus: resultForHTTPStatus(http.StatusBadGateway),
				InputTokens: inputTokens, EstimatedCostUSD: estimatedCost,
				CostKnown: costKnown, UsageSource: "estimated", LatencyMS: time.Since(start).Milliseconds(),
			})
			writeAPIError(w, http.StatusBadGateway, "upstream_error", "could not read upstream response")
			return
		}
		var upstreamResponse ChatResponse
		if json.Unmarshal(responseBody, &upstreamResponse) == nil && upstreamResponse.Usage != nil {
			promptTokens = upstreamResponse.Usage.PromptTokens
			completionTokens = upstreamResponse.Usage.CompletionTokens
			usageSource = "provider"
		} else {
			promptTokens = inputTokens
			completionTokens = responseCompletionTokens(responseBody)
		}
		estimatedCost, costKnown = h.estimateCost(req.Model, promptTokens, completionTokens)
		setCostEstimateHeaders(w.Header(), estimatedCost, costKnown)
		if reservation != nil {
			if costKnown && !h.BudgetTracker.SetActual(reservation, estimatedCost) {
				h.BudgetTracker.Finish(reservation, estimatedCost)
				reservation = nil
				h.recordRequest(r.Context(), store.RequestLog{
					SessionID: sessionID, Model: req.Model, StatusCode: http.StatusTooManyRequests,
					Provider: providerName, CacheStatus: "BUDGET_EXCEEDED_UPSTREAM",
					InputTokens: promptTokens, OutputTokens: completionTokens,
					EstimatedCostUSD: estimatedCost, CostKnown: true, UsageSource: usageSource,
					LatencyMS: time.Since(start).Milliseconds(),
				})
				writeBudgetExceeded(w)
				return
			}
			h.BudgetTracker.Finish(reservation, estimatedCost)
			reservation = nil
		} else if costKnown {
			h.BudgetTracker.RecordSpend(sessionID, estimatedCost)
		}
		if cacheEligible && h.Store != nil && status == http.StatusOK {
			if err := h.Store.PutCache(r.Context(), req.Model, cacheIdentity.ExactHash, cacheIdentity.ScopeHash,
				cacheIdentity.RequestJSON, string(responseBody), cacheQueryVector, time.Hour); err != nil {
				slog.Error("store completion cache entry", "error", err)
			}
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(status)
		unmasked := redactor.Unmask(string(responseBody))
		_, _ = io.WriteString(w, unmasked)
	}

	if h.Store != nil {
		if err := h.Store.RecordRequest(r.Context(), store.RequestLog{
			SessionID: sessionID, Model: req.Model, StatusCode: status,
			Provider: providerName, CacheStatus: requestCacheStatus,
			InputTokens: promptTokens, OutputTokens: completionTokens,
			EstimatedCostUSD: estimatedCost, CostKnown: costKnown, UsageSource: usageSource,
			LatencyMS: time.Since(start).Milliseconds(),
		}); err != nil {
			slog.Error("record completed request", "error", err)
		}
	}
}

func (h *Handler) recordRequest(ctx context.Context, args store.RequestLog) {
	if h.Store == nil {
		return
	}
	if err := h.Store.RecordRequest(ctx, args); err != nil {
		slog.Error("record request", "error", err)
	}
}

func resultForHTTPStatus(status int) string {
	statusText := http.StatusText(status)
	if statusText == "" {
		return "HTTP_" + strconv.Itoa(status)
	}
	return strings.ToUpper(strings.NewReplacer(" ", "_", "-", "_", "'", "").Replace(statusText))
}

type streamResult struct {
	cost             float64
	promptTokens     int
	completionTokens int
	costKnown        bool
	usageSource      string
	budgetExceeded   bool
}

func (h *Handler) relaySSE(
	w http.ResponseWriter,
	flusher http.Flusher,
	body io.Reader,
	cancel context.CancelFunc,
	sessionID, model string,
	reservation *firewall.BudgetReservation,
	inputTokens int,
	costKnown bool,
	redactor *firewall.PIIRedactor,
	cacheEligible bool,
	identity cache.RequestIdentity,
	cacheQueryVector [256]float32,
) streamResult {
	result := streamResult{promptTokens: inputTokens, costKnown: costKnown, usageSource: "estimated"}
	if costKnown {
		result.cost, _ = h.estimateCost(model, inputTokens, 0)
	}
	reader := bufio.NewReader(body)
	var cachedContent strings.Builder
	var outputContent strings.Builder
	done := false
	updateActual := func() bool {
		if !result.costKnown {
			return true
		}
		var ok bool
		result.cost, ok = h.estimateCost(model, result.promptTokens, result.completionTokens)
		if !ok {
			result.costKnown = false
			return true
		}
		return h.BudgetTracker.SetActual(reservation, result.cost)
	}
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				done = true
				tail := redactor.UnmaskStreamChunk("", true)
				if tail != "" {
					frame, _ := json.Marshal(map[string]any{
						"choices": []any{map[string]any{
							"index": 0, "delta": map[string]any{"content": tail},
						}},
					})
					_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
				}
			} else if payload != "" {
				var frame ChatResponse
				if json.Unmarshal([]byte(payload), &frame) == nil {
					frameMap := make(map[string]any)
					_ = json.Unmarshal([]byte(payload), &frameMap)
					for _, choice := range frame.Choices {
						if choice.Delta != nil {
							deltaText := messageText(choice.Delta.Content)
							if deltaText != "" {
								cachedContent.WriteString(deltaText)
								outputContent.WriteString(deltaText)
								result.completionTokens = firewall.EstimateOutputTokens(outputContent.String())
							}
						}
					}
					if frame.Usage != nil {
						result.promptTokens = frame.Usage.PromptTokens
						result.completionTokens = frame.Usage.CompletionTokens
						result.usageSource = "provider"
					}
					if !updateActual() {
						result.budgetExceeded = true
						writeSSEBudgetExceeded(w, flusher)
						cancel()
						h.BudgetTracker.Finish(reservation, result.cost)
						return result
					}
					if frameMap != nil {
						transformed, transformErr := unmaskSSEFrame(frameMap, redactor)
						if transformErr == nil {
							line = "data: " + transformed + "\n"
						} else {
							line = redactor.Unmask(line)
						}
					}
				}
			}

			_, _ = io.WriteString(w, line)
			flusher.Flush()
		}
		if err != nil {
			if result.costKnown && reservation == nil {
				h.BudgetTracker.RecordSpend(sessionID, result.cost)
			} else if reservation != nil {
				if err != io.EOF {
					_, result.cost = h.BudgetTracker.FinishReserved(reservation)
				} else {
					h.BudgetTracker.Finish(reservation, result.cost)
				}
			}
			if done && cacheEligible && h.Store != nil && cachedContent.Len() > 0 {
				response := ChatResponse{
					ID: "chatcmpl-nanogate-cache", Object: "chat.completion", Model: model,
					Choices: []Choice{{
						Index:        0,
						Message:      &ChatMessage{Role: "assistant", Content: cachedContent.String()},
						FinishReason: stringPointer("stop"),
					}},
					Usage: &Usage{PromptTokens: result.promptTokens, CompletionTokens: result.completionTokens,
						TotalTokens: result.promptTokens + result.completionTokens},
				}
				if responseJSON, marshalErr := json.Marshal(response); marshalErr == nil {
					if putErr := h.Store.PutCache(context.Background(), model, identity.ExactHash, identity.ScopeHash,
						identity.RequestJSON, string(responseJSON), cacheQueryVector, time.Hour); putErr != nil {
						slog.Error("store streamed cache response", "error", putErr)
					}
				} else {
					slog.Error("marshal streamed cache response", "error", marshalErr)
				}
			}
			if err != io.EOF {
				slog.Error("read upstream stream", "error", err)
			}
			return result
		}
	}
}

func redactRequestBody(body []byte, redactor *firewall.PIIRedactor) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	messages, ok := request["messages"].([]any)
	if ok {
		for index, rawMessage := range messages {
			message, ok := rawMessage.(map[string]any)
			if !ok {
				continue
			}
			messagesValue := redactValue(message, redactor)
			messages[index] = messagesValue
		}
	}
	var result bytes.Buffer
	encoder := json.NewEncoder(&result)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(request); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(result.Bytes()), nil
}

func redactValue(value any, redactor *firewall.PIIRedactor) any {
	switch typed := value.(type) {
	case string:
		return redactor.Redact(typed)
	case []any:
		for i := range typed {
			typed[i] = redactValue(typed[i], redactor)
		}
		return typed
	case map[string]any:
		for key, child := range typed {
			typed[key] = redactValue(child, redactor)
		}
		return typed
	default:
		return value
	}
}

func applyOutputTokenLimit(body []byte, allowed int, model string) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	field := "max_tokens"
	if value, ok := request["max_completion_tokens"]; ok {
		field = "max_completion_tokens"
		if number, ok := value.(float64); !ok {
			return nil, fmt.Errorf("max_completion_tokens must be numeric")
		} else if int(number) < allowed {
			allowed = int(number)
		}
	} else if _, ok := request["max_tokens"]; !ok && usesCompletionTokenLimit(model) {
		field = "max_completion_tokens"
	} else if value, ok := request["max_tokens"]; ok {
		if number, ok := value.(float64); !ok {
			return nil, fmt.Errorf("max_tokens must be numeric")
		} else if int(number) < allowed {
			allowed = int(number)
		}
	}
	if allowed < 1 {
		return nil, fmt.Errorf("budget does not allow output tokens")
	}
	request[field] = allowed
	return json.Marshal(request)
}

func usesCompletionTokenLimit(model string) bool {
	model = strings.ToLower(model)
	return strings.HasPrefix(model, "o1") ||
		strings.HasPrefix(model, "o3") ||
		strings.HasPrefix(model, "gpt-4.1") ||
		strings.HasPrefix(model, "gpt-5")
}

func cacheNamespace(r *http.Request, redactPII bool) string {
	token := bearerToken(r.Header.Get("Authorization"))
	if token == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		token = "anonymous:" + host
	}
	hash := sha256.Sum256([]byte(token))
	redaction := "redact-off"
	if redactPII {
		redaction = "redact-on"
	}
	return fmt.Sprintf("%x:%s", hash[:], redaction)
}

func bearerToken(header string) string {
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return ""
	}
	return fields[1]
}

func responseCompletionTokens(body []byte) int {
	var response ChatResponse
	if json.Unmarshal(body, &response) == nil {
		for _, choice := range response.Choices {
			if choice.Message != nil {
				return firewall.EstimateOutputTokens(messageText(choice.Message.Content))
			}
		}
	}
	return 0
}

func unmaskSSEFrame(frame map[string]any, redactor *firewall.PIIRedactor) (string, error) {
	rawChoices, ok := frame["choices"].([]any)
	if ok {
		for _, rawChoice := range rawChoices {
			choice, ok := rawChoice.(map[string]any)
			if !ok {
				continue
			}
			delta, ok := choice["delta"].(map[string]any)
			if !ok {
				continue
			}
			if content, ok := delta["content"].(string); ok {
				delta["content"] = redactor.UnmaskStreamChunk(content, false)
			}
		}
	}
	var result bytes.Buffer
	encoder := json.NewEncoder(&result)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(frame); err != nil {
		return "", err
	}
	return strings.TrimSpace(result.String()), nil
}

func tailMessage(messages []ChatMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" || messages[i].Role == "tool" {
			return messageText(messages[i].Content)
		}
	}
	if len(messages) == 0 {
		return ""
	}
	return messageText(messages[len(messages)-1].Content)
}

func messageText(content any) string {
	if content == nil {
		return ""
	}
	switch value := content.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, item := range value {
			if text, ok := item.(map[string]any); ok {
				if part, ok := text["text"].(string); ok {
					parts = append(parts, part)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		encoded, err := json.Marshal(content)
		if err == nil {
			return string(encoded)
		}
		return fmt.Sprint(content)
	}
}

func writeBudgetExceeded(w http.ResponseWriter) {
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    "budget_exceeded",
			"message": "NanoGate stopped request: X-Max-Budget-USD exceeded.",
		},
	})
}

func writeSSEBudgetExceeded(w http.ResponseWriter, flusher http.Flusher) {
	w.Header().Del("Content-Length")
	payload := `{"error":{"code":"budget_exceeded","message":"NanoGate stopped stream: X-Max-Budget-USD exceeded."}}`
	_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	flusher.Flush()
}

func (h *Handler) serveCacheHit(w http.ResponseWriter, entry store.CacheEntry, redactor *firewall.PIIRedactor, stream bool, model string) {
	w.Header().Set("X-NanoGate-Cache", "HIT")
	savedUSD, known := h.cachedResponseCost(model, entry)
	if known {
		w.Header().Set("X-NanoGate-Saved-USD", fmt.Sprintf("%.6f", savedUSD))
	} else {
		w.Header().Set("X-NanoGate-Cost-Estimate", "unavailable")
	}
	unmasked := redactor.Unmask(entry.ResponseJSON)
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "streaming not supported")
			return
		}
		var response ChatResponse
		content := ""
		if json.Unmarshal([]byte(unmasked), &response) == nil {
			for _, choice := range response.Choices {
				if choice.Message != nil {
					content = messageText(choice.Message.Content)
					break
				}
			}
		}
		frame := map[string]any{
			"id": "chatcmpl-nanogate-cache", "object": "chat.completion.chunk", "created": time.Now().Unix(),
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": content},
				"finish_reason": "stop",
			}},
		}
		encoded, _ := json.Marshal(frame)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", encoded)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, unmasked)
}

func (h *Handler) cachedResponseCost(model string, entry store.CacheEntry) (float64, bool) {
	var response ChatResponse
	if err := json.Unmarshal([]byte(entry.ResponseJSON), &response); err != nil {
		return 0, false
	}
	if response.Usage != nil {
		return h.estimateCost(model, response.Usage.PromptTokens, response.Usage.CompletionTokens)
	}
	var request map[string]any
	if err := json.Unmarshal([]byte(entry.RequestJSON), &request); err != nil {
		return 0, false
	}
	promptTokens := firewall.EstimateInputTokens([]byte(entry.RequestJSON))
	completionTokens := 0
	for _, rawChoice := range response.Choices {
		if rawChoice.Message != nil {
			completionTokens = firewall.EstimateOutputTokens(messageText(rawChoice.Message.Content))
			break
		}
	}
	if _, ok := request["model"]; !ok {
		return 0, false
	}
	return h.estimateCost(model, promptTokens, completionTokens)
}

func (h *Handler) lookupPricing(model string) (firewall.ModelPricing, bool) {
	return firewall.LookupPricingWithOverridesAndFX(model, h.Pricing, h.INRPerUSD)
}

func (h *Handler) estimateCost(model string, inputTokens, outputTokens int) (float64, bool) {
	return firewall.EstimateCostWithOverridesAndFX(model, inputTokens, outputTokens, h.Pricing, h.INRPerUSD)
}

func setCostEstimateHeaders(header http.Header, costUSD float64, known bool) {
	if !known {
		header.Set("X-NanoGate-Cost-Estimate", "unavailable")
		return
	}
	header.Set("X-NanoGate-Cost-Estimate", fmt.Sprintf("%.6f", costUSD))
	header.Set("X-NanoGate-Cost-Currency", "USD")
}

func taskSessionFromRequest(r *http.Request) (store.TaskSession, bool) {
	session, ok := r.Context().Value(taskSessionContextKey{}).(store.TaskSession)
	return session, ok
}

func isLocalOwnerRequest(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
		return false
	}
	remoteAddr := r.RemoteAddr
	if peer, ok := r.Context().Value(socketPeerContextKey{}).(string); ok {
		remoteAddr = peer
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sessionIDForRequest(r *http.Request) string {
	if session, scoped := taskSessionFromRequest(r); scoped {
		return session.ID
	}
	return requestSessionID(r)
}

func stringPointer(value string) *string {
	return &value
}

func sessionIdentity(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	keyHash := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	return host + "|" + fmt.Sprintf("%x", keyHash[:])
}

func requestSessionID(r *http.Request) string {
	explicit := strings.TrimSpace(r.Header.Get("X-Session-ID"))
	if explicit == "" {
		return sessionIdentity(r)
	}
	principal := bearerToken(r.Header.Get("Authorization"))
	if principal == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		principal = "anonymous:" + host
	}
	hash := sha256.Sum256([]byte(principal))
	return fmt.Sprintf("%x:%s", hash[:8], explicit)
}

func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		if strings.EqualFold(key, "Authorization") ||
			strings.EqualFold(key, "Content-Length") ||
			strings.EqualFold(key, "Host") ||
			strings.EqualFold(key, "X-NanoGate-Provider") {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func (h *Handler) selectUpstream(name string) (NamedUpstream, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSpace(h.DefaultUpstream)
	}
	if name == "" {
		name = "default"
	}
	if upstream, ok := h.Upstreams[name]; ok {
		if upstream.Name == "" {
			upstream.Name = name
		}
		return upstream, true
	}
	if len(h.Upstreams) == 0 && name == "default" {
		return NamedUpstream{
			Name:    "default",
			BaseURL: h.UpstreamBaseURL,
			APIKey:  h.UpstreamAPIKey,
		}, true
	}
	return NamedUpstream{}, false
}

func copyResponseHeaders(dst, src http.Header) {
	for _, key := range []string{"Content-Type", "Content-Length", "Cache-Control"} {
		if value := src.Get(key); value != "" {
			dst.Set(key, value)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": APIError{Code: code, Message: message, Type: "invalid_request_error"},
	})
}
