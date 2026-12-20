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
- `nanogate start` uses the selected model as the dashboard replay default and opens the embedded dashboard.

Budget estimates use provider token usage when available, otherwise a conservative token estimate. They are estimates, not an exact billing guarantee. Unknown-priced models are rejected for capped requests rather than assigned an invented rate.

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

```bash
nanogate version
nanogate stats
nanogate keygen -name local
nanogate replay -prompt "Summarize this request"
```

If NanoGate virtual keys are configured, protected `/v1/*` and `/api/*` endpoints require `Authorization: Bearer <key>`. Virtual keys are stored hashed. The service defaults to loopback; non-loopback listening requires a key.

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

```bash
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/nanogate
```

GitHub Actions runs tests and cross-builds macOS, Linux, and Windows binaries. Version tags produce release archives and checksums. The Homebrew Formula pins the release source archive, so its version and SHA-256 must be updated when publishing a newer release.
