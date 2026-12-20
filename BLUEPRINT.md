# NanoGate Blueprint

NanoGate is a local, single-binary, provider-neutral AI execution firewall written in Go.
It provides OpenAI-compatible ingress while controlling upstream model spend and agent behavior.

## v1 objectives

1. OpenAI-compatible chat completions and model listing.
2. Runaway agent loop circuit breaker.
3. Per-session hard dollar budget enforcement, including streaming requests.
4. Local semantic cache with pure-Go defaults and optional embedding providers.
5. Reversible PII and secret redaction.
6. Embedded request-history dashboard.
7. SQLite-backed persistent request and circuit history.

## Repository layout

```text
cmd/nanogate/       CLI entrypoint
internal/config/    YAML configuration
internal/store/     SQLite schema and persistence
internal/proxy/     HTTP ingress and upstream transport
internal/firewall/  Loop detection, budgets, PII redaction
internal/cache/     Local embeddings and semantic cache
internal/ui/        Embedded request-history dashboard
```
