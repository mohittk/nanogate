<div align="center">
  <img src="docs/assets/nanogate-mark.svg" alt="NanoGate gate mark" width="88">
  <h1>NanoGate</h1>
  <p><strong>Per-task budget and loop guardrails for coding agents—running locally, without another gateway stack. Keep AI agents on budget. Catch runaway loops before they run up your model bill.</strong></p>
</div>

![NanoGate sits between an AI agent and its model provider, applying local budget, loop, privacy, and cache guardrails.](docs/assets/nanogate-social-preview.png)

NanoGate is a local-first, OpenAI-compatible gateway for developers running coding agents and other LLM-powered tools. Point an existing client at NanoGate and it forwards requests to your provider while applying configurable spend and behavior guardrails on your machine.

## Why use NanoGate?

An agent can make many model calls while retrying, exploring, or getting stuck in a loop. Provider dashboards show usage after the fact; NanoGate adds controls in the request path:

| What you want to prevent or see | What NanoGate does |
| --- | --- |
| One task making too many calls | Applies per-session budget caps using configured model prices. |
| Repeated prompts burning tokens | Detects similar prompts and temporarily breaks runaway loops. |
| Sensitive strings sent upstream | Optionally redacts supported patterns before forwarding and restores them in the response. |
| Repeated eligible requests | Caches eligible deterministic responses locally in SQLite. |
| Usage that's hard to inspect | Shows request history, estimated spend, cache hits, and loop events in a local dashboard. |

NanoGate is useful when you want these guardrails without sending prompts through a separately hosted gateway or running a database server. It does not replace your model provider or its billing: cost figures are estimates, and budget enforcement depends on accurate model pricing being configured.

## Install on macOS

Install NanoGate from its public Homebrew tap:

```bash
brew tap mohittk/nanogate https://github.com/mohittk/nanogate.git
brew trust mohittk/nanogate
brew install nanogate
```

The tap is public, so no GitHub login or API token is needed. Homebrew 7 asks you to trust a third-party tap once; review the public repository before trusting it. The Formula builds NanoGate from source, with Homebrew installing Go as a build dependency. No Apple account or Go commands are needed. Later installs use `brew install nanogate`; updates use `brew upgrade nanogate`.

The macOS release archives are unsigned and may be blocked by Gatekeeper; use the Homebrew Formula on macOS.

## First run

Run the guided setup:

```bash
nanogate setup
```

Setup asks you to enter your OpenAI-compatible upstream URL and model ID, then your pricing currency and API key. No provider is preselected. API-key input is hidden and the key is stored in the macOS Keychain; the generated configuration contains only a Keychain reference. The wizard offers known model prices and supports entering prices in USD or INR.

Start NanoGate:

```bash
nanogate start
```

This starts the proxy in the foreground and opens `http://127.0.0.1:8080/ui` in your browser. Leave the terminal open while using NanoGate; press Ctrl-C to stop it. You do not need to install Go or run Go commands yourself; Homebrew handles the build dependency.

## Send a request

Point an OpenAI-compatible client at `http://127.0.0.1:8080/v1`, or test directly:

```bash
curl -i http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H 'X-Session-ID: my-task-1' \
  -d '{"model":"gemma-4-E4B-it","messages":[{"role":"user","content":"Say hello"}]}'
```

NanoGate also supports streaming:

```bash
curl -N http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H 'X-Session-ID: my-stream-test' \
  -d '{"model":"gemma-4-E4B-it","stream":true,"messages":[{"role":"user","content":"Say hello"}]}'
```

Use `X-Cache-Control: bypass` when you want to test a live upstream response instead of a cache hit.

## Features and request headers

| Header | Purpose |
| --- | --- |
| `X-Session-ID` | Groups requests for budget and loop tracking. Use a distinct ID for each task. |
| `X-Max-Budget-USD` | Sets or lowers a persistent session spend cap. The cap applies to later requests in that session, even if they omit this header. |
| `X-Cache-Control` | `bypass` skips cache lookup; `force-refresh` skips lookup and refreshes the cache. |
| `X-PII-Redact` | Overrides configured PII redaction for a request (`true` or `false`). |

Other protections include:

- Repeated similar prompts in a session can trip a temporary circuit breaker.
- Eligible deterministic requests can be cached in SQLite; tool-using requests bypass the cache.
- Supported PII is replaced before forwarding and restored in responses. Use test data when checking this behavior.
- `nanogate start` opens the embedded dashboard.

Budget estimates use provider token usage when available, otherwise a conservative token estimate. They are estimates, not an exact billing guarantee. Unknown-priced models are rejected for capped requests rather than assigned an invented rate.

### Task-scoped agent sessions

Create a separate credential and spend cap for each coding task:

```bash
nanogate session start -name "Fix login flow" -budget-usd 0.50
```

The command prints the OpenAI-compatible base URL and a generated NanoGate API key. Configure your agent with those values using its normal API key and base-URL settings; it does not need NanoGate-specific session or budget headers. The key pins all of its requests to the named session, and requests cannot raise the saved budget cap.

For a shell-based client that reads the standard OpenAI environment variables, use the printed values:

```bash
export OPENAI_BASE_URL="http://127.0.0.1:8080/v1"
export OPENAI_API_KEY="<the generated key>"
```

After the task, view the metadata-only receipt and revoke the credential:

```bash
nanogate session report <session-id>
nanogate session report -json <session-id>
nanogate session end <session-id>
```

### Dashboard request history

The authenticated `GET /api/requests` endpoint returns 25 requests by default and supports cursor pagination with `limit` (1-100) and `cursor` (the previous response's `next_cursor`). The response contains `requests` and `has_more`; when more results exist, `next_cursor` is the ID to pass on the next request. Cursors use descending request IDs, so new requests do not shift results on later pages.

Filters apply across the full request history and can be combined: `q` searches task/session IDs and model names, `status` matches an HTTP status code, and `cache_status` matches a cache result. Repeat the same filters when requesting the next cursor. Task-session keys remain restricted to their own session; global keys can browse all sessions.

The receipt shows estimated spend, remaining budget, request and cache counts, loop-breaker and blocked-request counts, and provider-reported versus estimated token usage. Spend is an estimate, not a provider invoice. The receipt excludes prompt and response text; however, NanoGate's local response cache can store request and response data while enabled. Set `cache.enabled: false` in the configuration to disable that cache. The dashboard opened with a task-session key is limited to that session.

### Try a task session locally

If NanoGate is not configured yet, run `nanogate setup` once. Start the gateway in Terminal 1 and leave it running:

```bash
nanogate start
```

In Terminal 2, create a session and copy its printed API key and base URL:

```bash
nanogate session start -name "Manual smoke test" -budget-usd 0.05
```

For testing from a source checkout instead of an installed binary, replace each `nanogate` command in this section with `go run ./cmd/nanogate`.

Set the printed values in your terminal, then list the configured model:

```bash
export NANOGATE_BASE_URL="http://127.0.0.1:8080/v1"
export NANOGATE_API_KEY="<generated NanoGate key>"

curl -H "Authorization: Bearer $NANOGATE_API_KEY" \
  "$NANOGATE_BASE_URL/models"
```

Replace `YOUR_MODEL_ID` below with a model from that response. Use a model with configured pricing to test a capped request:

```bash
curl -i "$NANOGATE_BASE_URL/chat/completions" \
  -H "Authorization: Bearer $NANOGATE_API_KEY" \
  -H "Content-Type: application/json" \
  -H "X-Cache-Control: bypass" \
  -d '{"model":"YOUR_MODEL_ID","messages":[{"role":"user","content":"Reply with OK"}]}'
```

The request should succeed without `X-Session-ID` or `X-Max-Budget-USD`. Check the receipt and open the dashboard at `http://127.0.0.1:8080/ui`; when prompted, enter the task key:

```bash
nanogate session report <session-id>
```

To check budget blocking, create another session with a very small cap and send it a request using a priced model. It should return `429 budget_exceeded`; an unpriced model is rejected with `422 pricing_unavailable` instead:

```bash
nanogate session start -name "Budget block test" -budget-usd 0.000000001
```

End the first session to revoke its key. A subsequent request to `/models` using that key should return `401`; its receipt remains available through the local CLI:

```bash
nanogate session end <session-id>
nanogate session report <session-id>
```

If you started the gateway with a custom `-config` or `-data-dir`, pass the same option to the session commands so they use the same local database.

## Pricing and currency

NanoGate accounts for spend internally in USD so session caps and dashboard totals use one currency. Model prices can be entered in either USD or INR; INR prices are converted using `exchange_rates.inr_per_usd`.

The built-in `gemma-4-E4B-it` rate is ₹3 input and ₹8 output per million tokens, based on the Krutrim catalogue value shown during setup. The default reference conversion is 1 USD = 92.31 INR, dated 2026-12-18. Provider prices and exchange rates can change; update the rate in your config when needed.

Example YAML override:

```yaml
exchange_rates:
  inr_per_usd: 92.31
  as_of: "2026-12-18"

pricing:
  gemma-4-E4B-it:
    currency: INR
    input_per_million: 3
    output_per_million: 8
  my-usd-model:
    currency: USD
    input_per_million: 1.0
    output_per_million: 2.0
```

Legacy `input_per_million_usd` and `output_per_million_usd` entries remain supported.

## Dashboard and CLI

Open `http://127.0.0.1:8080/ui` while NanoGate is running. The dashboard shows known provider spend estimates, cache activity, recent requests, unpriced requests, and loop events.
The recent request list can be filtered by task/session ID, model, status, or cache result.

```bash
nanogate version
nanogate stats
nanogate keygen -name local
nanogate replay -prompt "Summarize this request"
nanogate session start -name "Add tests" -budget-usd 0.25
```

If NanoGate virtual keys are configured, `/v1/*` and remote dashboard API requests require `Authorization: Bearer <key>`. The loopback dashboard provides the local owner view without a key; task keys still see only their own session. Virtual keys are stored hashed. The service defaults to loopback; non-loopback listening requires a key.

## Configuration and data

The default user configuration and SQLite data live under the operating system's user configuration directory in `nanogate/`. Provider secrets are kept in the system keychain. Setup accepts `-config path` to use another config location; `nanogate start -config path` starts from that file.

The `serve` command remains available for development and manual configuration:

```bash
nanogate serve \
  -address 127.0.0.1:8080 \
  -upstream https://api.openai.com \
  -upstream-api-key "$OPENAI_API_KEY"
```

## Development and releases

If NanoGate has not been configured on this machine, run `go run ./cmd/nanogate setup` once before starting the development server.

Run the Homebrew installation and the source checkout side by side without sharing a port or request database:

```bash
# Terminal 1: Homebrew installation
nanogate start

# Terminal 2, from the repository: source checkout
make dev
```

The Homebrew dashboard opens at `http://127.0.0.1:8080/ui`; the development dashboard opens at `http://127.0.0.1:8082/ui`. Development data is stored in the gitignored `.nanogate-dev/` directory. Use the same `-data-dir ./.nanogate-dev` option for development task-session commands.

```bash
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/nanogate
```

GitHub Actions runs tests and cross-builds macOS, Linux, and Windows binaries. Pushing a version tag produces release archives and checksums, then opens a pull request to update the Homebrew Formula's source URL and SHA-256. Review and merge that pull request to publish the release through Homebrew.
