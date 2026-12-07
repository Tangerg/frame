export GOWORK := off
.PHONY: check check-imports test-go test-js test-python test-dev security tools example build hooks
check: check-imports test-go test-js test-python security
# The Go compiler refuses package cycles and oxlint refuses module cycles.
check-imports:
	python3 -m pylint --disable=all --enable=cyclic-import --score=n --persistent=n \
		sdk/python/src/frame_sdk sdk/python/tests examples/authoring/python examples/authoring/development/process scripts
tools:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
	go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
	python3 -m pip install pylint==4.1.5
security:
	govulncheck ./...
test-go:
	@unformatted="$$(find . \( -name node_modules -o -name .git -o -name dist \) -prune -o -name '*.go' -type f -exec gofmt -l {} +)" || exit 1; \
	if [ -n "$$unformatted" ]; then printf 'gofmt required:\n%s\n' "$$unformatted"; exit 1; fi
	go test -race ./...
	go vet ./...
	golangci-lint run ./...
test-js:
	npm run check
test-python:
	python3 scripts/check-python-sdk.py --development
test-dev:
	npm run build
	node --test examples/authoring/development/*.test.mjs
example: test-dev
	go run ./examples/document-indexer
	go test -tags frame_interop -count=1 ./sdk/go/managed
build:
	go build ./cmd/frame ./cmd/frame-runner ./cmd/framedev
	npm run build

hooks:
	git config core.hooksPath .githooks
