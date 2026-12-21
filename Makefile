export GOWORK := off
.PHONY: check test-go test-js test-dev security tools example
check: test-go test-js security
tools:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
	go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
security:
	govulncheck ./...
# golangci-lint also runs gofmt and vet.
test-go:
	go test -race ./...
	golangci-lint run ./...
test-js:
	npm run check
test-dev:
	npm run build
	node --test examples/authoring/development/*.test.mjs
example: test-dev
	go run ./examples/document-indexer
	go test -tags frame_interop -count=1 ./runtime/managed
