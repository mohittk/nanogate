<div align="center">
  <img src="docs/assets/nanogate-mark.svg" alt="NanoGate gate mark" width="88">
  <h1>NanoGate</h1>
  <p><strong>Per-task budget and loop guardrails for coding agents—running locally, without another gateway stack. Keep AI agents on budget. Catch runaway loops before they run up your model bill.</strong></p>
</div>

[Visit the NanoGate website](https://mohittk.github.io/nanogate/) · [Get started](https://mohittk.github.io/nanogate/#get-started)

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

## Install on Linux or Windows

Linux and Windows archives are available on [GitHub Releases](https://github.com/mohittk/nanogate/releases), for x86-64 (`amd64`) and ARM64 (`arm64`). CI runs tests on Linux and cross-builds both platforms; the complete setup and usage flow has not yet been verified on Linux or Windows.

The instructions below require a release that includes setup-generated NanoGate client keys. Older releases, including v0.1.4, work differently.

**Linux:** Download the matching `linux_amd64` or `linux_arm64` `.tar.gz` archive, extract it, and open a terminal in the extracted folder:

```bash
chmod +x ./nanogate
./nanogate version
```

Setup requires an unlocked Secret Service keyring and a D-Bus user session, such as GNOME Keyring. Headless systems may need additional keyring setup. In the following examples, use `./nanogate` instead of `nanogate` and open each terminal in the extracted folder, unless the binary is on your `PATH`.

**Windows:** Download the matching `windows_amd64` or `windows_arm64` `.zip` archive, extract it, and open PowerShell in the extracted folder:

```powershell
.\nanogate.exe version
```

In the following examples, use `.\nanogate.exe` instead of `nanogate` and open each PowerShell window in the extracted folder, unless the binary is on your `PATH`. Windows uses Credential Manager for the provider key.

## First run

Run the guided setup:

```bash
nanogate setup
```

Setup is for first-time configuration. It asks for your provider name, OpenAI-compatible provider URL, model ID, pricing currency, and provider API key. The first provider becomes the default. The provider key is entered invisibly and stored in the system keychain; the generated configuration contains only a keychain reference. Setup also creates a NanoGate client key and prints it once. Save that key; clients use it to authenticate to NanoGate. The wizard offers known model prices and supports entering prices in USD or INR. Add more providers later with `nanogate provider add`; you do not need to rerun setup.

CLI headings are bold yellow, labels are bold cyan, and success messages are green when output is an interactive terminal. Guidance is yellow and security warnings are red. Color is disabled when output is redirected, when `TERM=dumb`, or when `NO_COLOR` is set.

Start NanoGate:

```bash
nanogate start
```

This starts the proxy in the foreground and tries to open `http://127.0.0.1:8080/ui` in your browser. If it does not open automatically, visit that address on the same machine. Leave the terminal open while using NanoGate; press Ctrl-C to stop it. On macOS, you do not need to install Go or run Go commands yourself; Homebrew handles the build dependency.

## Send a request

Point an OpenAI-compatible client at `http://127.0.0.1:8080/v1`, or test directly:

The key entered during setup is your **provider key**. NanoGate uses it when sending requests to your provider; do not send it from your client. Use the **NanoGate client key** printed by setup in your client’s API-key setting.

Every `/v1/*` request must include `Authorization: Bearer <NanoGate key>`. A missing or invalid key returns `401 Unauthorized`. The setup key works for general requests. A task session creates a separate key limited to that task.

`X-Session-ID` is an optional label for grouping general requests; it does not authenticate a request. To create another general client key, run `nanogate keygen -name curl-test` and save the printed key. Existing installations without a setup key can use this command to create one.

```bash
export NANOGATE_API_KEY="<NanoGate client key printed by setup>"

curl -i http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $NANOGATE_API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'X-Session-ID: curl-demo' \
  -d '{"model":"gemma-4-E4B-it","messages":[{"role":"user","content":"Say hello"}]}'
```

NanoGate also supports streaming:

```bash
curl -N http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $NANOGATE_API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'X-Session-ID: stream-demo' \
  -d '{"model":"gemma-4-E4B-it","stream":true,"messages":[{"role":"user","content":"Say hello"}]}'
```

Use `X-Cache-Control: bypass` when you want to test a live upstream response instead of a cache hit.

## Features and request headers

| Header | Purpose |
| --- | --- |
| `X-Session-ID` | Groups general requests for budget and loop tracking. Reuse an ID for requests in the same group. Task-session keys identify their task automatically. |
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

The command prints the OpenAI-compatible base URL and a task-specific NanoGate API key. Configure your agent with those values using its normal API-key and base-URL settings. The agent sends the key as a Bearer token; it pins requests to the named task, applies its saved budget cap, and does not require `X-Session-ID` or budget headers.

For a shell-based client that reads the standard OpenAI environment variables, use the printed values:

```bash
export OPENAI_BASE_URL="http://127.0.0.1:8080/v1"
export OPENAI_API_KEY="<the generated key>"
```

After the task, view the metadata-only receipt and end the session. This invalidates only the task key; your setup key remains valid for general requests:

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

In Terminal 2, create a session and copy its printed NanoGate API key and base URL. The printed key is the Bearer token your client must send with every request for this session; it is not the provider key entered during setup. You do not need `X-Session-ID` to identify a task session because the key already pins requests to it.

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
export NANOGATE_API_KEY="<NanoGate client key>"
nanogate replay -prompt "Summarize this request"
nanogate session start -name "Add tests" -budget-usd 0.25
```

Every `/v1/*` request and remote dashboard API request requires a valid NanoGate key. The loopback dashboard remains available to the local owner without a key; task keys see only their own session. NanoGate stores client-key hashes, not the keys themselves. The service defaults to loopback.

## Configuration and data

The installed CLI keeps its configuration and SQLite data under the operating system's user configuration directory in `nanogate/`. Provider secrets are kept in the system keychain; NanoGate client-key hashes are stored in SQLite. Setup accepts `-config path` to use another config location and stores its data beside that config.

### Providers

Setup configures your first (default) provider. Add other providers later without replacing the rest of the configuration. If you omit the name or URL, the CLI prompts for it:

```bash
nanogate provider add
nanogate provider add -name claude -url https://api.anthropic.com
nanogate provider list
nanogate provider default -name claude
```

Adding or rotating a provider prompts for its API key with hidden input and stores the key in the system keychain. The configuration stores only a keychain reference. Update or remove providers with `nanogate provider update -name claude -url URL`, `nanogate provider update -name claude -rotate-key`, and `nanogate provider remove -name claude`. Rename a provider with `nanogate provider update -name default -new-name krutrim`; renaming the default also updates the configured default. Use `nanogate provider default -name NAME` to change the default. Older configurations continue to use their first configured provider unless a default has been set.

NanoGate routes chat-completion requests to the default provider unless the client selects one with `X-NanoGate-Provider`. The routing header is consumed by NanoGate and is not forwarded. `/v1/models` keeps its existing local default-model response.

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $NANOGATE_API_KEY" \
  -H "X-NanoGate-Provider: claude" \
  -H 'Content-Type: application/json' \
  -d '{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"Say hello"}]}'
```

An unrecognized provider name returns `400 unknown_provider`; NanoGate does not silently fall back. If NanoGate cannot reach a configured provider, it returns `503 upstream_error`; provider HTTP responses are passed through. The dashboard records the configured provider name and supports filtering request history by exact provider name (case-insensitive). API keys are not included in request history or dashboard data. Claude is supported through its OpenAI-compatible endpoint; native Anthropic Messages API support is not included.

### Resetting NanoGate

To intentionally start over, stop NanoGate and run `nanogate reset`. After you type `RESET` to confirm, this removes the configuration, local database (including request history, sessions, budgets, cache, and client keys), and provider credentials referenced by that configuration. Run `nanogate setup` afterward to configure NanoGate again. Reset is never automatic: upgrades preserve existing data and migrate the database as needed. To reset only the source-checkout profile, specify `-config ./nanogate/dev/config.yaml`.

The `serve` command remains available for development and manual configuration:

```bash
nanogate keygen -name local -data-dir ./data

nanogate serve \
  -address 127.0.0.1:8080 \
  -upstream https://api.openai.com \
  -upstream-api-key "$OPENAI_API_KEY"
```

Use the printed NanoGate key in client requests as `Authorization: Bearer <key>`. The `-upstream-api-key` value is only for NanoGate to authenticate to the provider.

## Development and releases

The source checkout uses a separate, gitignored development profile at `nanogate/dev/config.yaml` with its database in `nanogate/dev/data`. This does not read or modify the installed CLI's config or database, and its commands do not inherit `NANOGATE_UPSTREAM_API_KEY`. Create it once:

```bash
make dev-setup
```

This prompts for a provider and prints a NanoGate client key. Save the key for requests to the development server. Run the installed CLI and source checkout side by side without sharing config or data:

```bash
# Terminal 1: Homebrew installation
nanogate start

# Terminal 2, from the repository: source checkout
make dev
```

The Homebrew dashboard opens at `http://127.0.0.1:8080/ui`; the development dashboard opens at `http://127.0.0.1:8082/ui`. Development config and data are stored under the gitignored `nanogate/dev/` directory. Add development providers interactively with `NANOGATE_UPSTREAM_API_KEY= go run ./cmd/nanogate provider add -config ./nanogate/dev/config.yaml`, or pass `-name` and `-url`. Provider credentials use distinct keychain entries; `make dev-reset` removes only credentials referenced by the development profile.

```bash
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/nanogate
```

GitHub Actions runs tests and cross-builds macOS, Linux, and Windows binaries. Pushing a version tag produces release archives and checksums, then opens a pull request to update the Homebrew Formula's source URL and SHA-256. Review and merge that pull request to publish the release through Homebrew.

The static website lives in `docs/`. To publish it, set **Settings → Pages → Build and deployment → Source** to **GitHub Actions**. The website workflow deploys changes pushed to `main` and can also be run manually. Release the matching NanoGate version before directing Homebrew users to instructions for newly added features.
