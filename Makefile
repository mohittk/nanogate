.PHONY: dev dev-setup dev-reset

dev-setup:
	NANOGATE_UPSTREAM_API_KEY= go run ./cmd/nanogate setup -config ./nanogate/dev/config.yaml

dev-reset:
	go run ./cmd/nanogate reset -config ./nanogate/dev/config.yaml

dev:
	@if [ ! -f ./nanogate/dev/config.yaml ]; then \
		echo "Development config missing; run 'make dev-setup' first."; \
		exit 1; \
	fi
	NANOGATE_UPSTREAM_API_KEY= go run ./cmd/nanogate start -config ./nanogate/dev/config.yaml -address 127.0.0.1:8082
