.PHONY: dev
dev:
	go run ./cmd/nanogate start -address 127.0.0.1:8082 -data-dir ./.nanogate-dev
