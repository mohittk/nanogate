# NanoGate Architecture

## System context

```text
AI client / agent
       |
       | OpenAI-compatible HTTP
       v
+------------------------------+
| NanoGate                     |
| - loop detection             |
| - budget enforcement         |
| - PII redaction              |
| - cache lookup               |
| - upstream routing           |
| - request logging            |
+------------------------------+
       |
       v
OpenAI-compatible APIs, including Krutrim and Ollama
```

## Design decisions

- **Single process, single binary:** no required Redis, PostgreSQL, Python, or CGO dependency.
- **SQLite authority:** request logs, cache entries, virtual keys, session budgets, and circuit events use embedded SQLite.
- **OpenAI-compatible ingress:** `/v1/chat/completions` and `/v1/models` are the supported public API surface.
- **Upstream compatibility:** NanoGate forwards OpenAI Chat Completions requests to one configured OpenAI-compatible upstream.
- **Local-first privacy:** PII originals are request-scoped and are never written to SQLite.
- **Credential handling:** guided setup stores upstream credentials in the operating system keychain and keeps only a keychain reference in YAML.
- **Budget scope:** session/task budgets use `X-Session-ID`; absent IDs use a stable identity derived from client IP and API-key hash.
- **Currency:** model price entries may use USD or INR; INR prices are converted to USD using the configured `exchange_rates.inr_per_usd`.
- **Streaming:** upstream SSE frames are relayed incrementally. Token usage and budget estimates are updated while streaming.

## Request lifecycle

1. Authenticate and derive a tenant-scoped session identity.
2. Load persisted session spend and any session cap.
3. Check loop-breaker state.
4. Redact PII from request message text when enabled.
5. Resolve model pricing and convert it to USD for budgets and spend totals.
6. Reserve budget and clamp output tokens when the session is capped.
7. Check exact/semantic cache eligibility.
8. Route to the configured upstream and relay a buffered or streaming response.
9. Reconcile usage and release the reservation.
10. Persist request metadata and eligible cache results.

## Storage schema

- `virtual_keys`
- `request_logs`
- `semantic_cache`
- `circuit_events`
- `session_budgets`

SQLite uses WAL mode, normal synchronization, and a busy timeout. The `data/` directory and local configuration files are excluded from source control.

## Implemented capabilities

- OpenAI-compatible `GET /v1/models` and `POST /v1/chat/completions` forwarding for buffered and streaming responses.
- Per-session loop detection using normalized prompt similarity, a sliding window, and a temporary breaker.
- Atomic budget reservations, persisted non-increasable session caps, model pricing, live stream accounting, and upstream cancellation at estimated budget exhaustion.
- USD and INR model pricing, an adjustable INR/USD reference rate, and USD-denominated session caps and dashboard totals.
- Reversible PII redaction for supported email, payment-card, Indian PAN/Aadhaar, and high-entropy secret patterns.
- Exact and semantic local caching with request/provider/tenant/privacy scoping; tool-using requests bypass cache.
- Embedded request-history dashboard at `/ui`, with server-side pagination and filters alongside request/statistics APIs and virtual-key management.
- Guided `nanogate setup` and `nanogate start` commands. Setup prompts for the upstream, default model, pricing currency, and key; the start command runs the service and opens the dashboard.
- macOS Homebrew Formula packaging from source plus GitHub Actions testing and GoReleaser archives for macOS, Linux, and Windows.

## MVP boundaries

NanoGate currently supports one configurable OpenAI-compatible upstream. Native Anthropic, Gemini, and other non-OpenAI ingress APIs, distributed clustering, and exact provider-specific billing tokenization are outside the current scope.

Tokenization, exchange rates, and provider pricing are estimates. Update model rates and the INR/USD reference rate in YAML when upstream prices or exchange rates change. Unknown model pricing fails closed for budget-capped calls rather than using an invented rate.

## Security and operations notes

- `/v1/*` always requires a valid NanoGate Bearer key. Remote dashboard APIs also require a key; loopback dashboard access uses the local-owner view.
- Setup creates a general client key, and task-session keys scope requests to a task. Client-key hashes are stored in SQLite.
- The service defaults to loopback and refuses to start without an active client key.
- The config file is written with owner-only permissions; upstream keys are stored in the system keychain.
- PII values are restored in responses, so user-visible replies may contain the original value even though the upstream received a placeholder.
- If upstream usage is unavailable after a reserved budget request, NanoGate conservatively counts the full reservation.
- The public GitHub repository allows Homebrew installation and release downloads without repository credentials.
