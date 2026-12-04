# Common tasks. Run `make help` for the list.

VERSION ?= 0.0.0-dev
LDFLAGS := -s -w -X main.version=$(VERSION)
GO      ?= go

.PHONY: help build windows test race lint dist clean

help: ## Show this help
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

build: ## Build ./source-type for this computer
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o source-type .

windows: ## Build build/windows-amd64/source-type.exe
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o build/windows-amd64/source-type.exe .

test: ## Run the tests
	$(GO) test ./...

race: ## Run the tests with the race detector (needs cgo)
	CGO_ENABLED=1 $(GO) test -race ./...

lint: ## Check formatting and run go vet
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	$(GO) vet ./...

dist: ## Build the release zips and manifest into dist/ (VERSION=x.y.z)
	scripts/package.sh $(VERSION)

clean: ## Remove build output
	rm -rf build dist source-type source-type.exe
