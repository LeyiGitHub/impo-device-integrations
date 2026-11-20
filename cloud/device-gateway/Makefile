.PHONY: fmt-check vet test test-race verify verify-agent-contract web-install web-dev web-build verify-web

GO_BUILD_CACHE := $(CURDIR)/.cache/go-build
GO_RACE_CACHE := $(CURDIR)/.cache/go-build-race

fmt-check:
	@unformatted="$$(gofmt -l $$(git ls-files '*.go'))"; \
	if [ -n "$$unformatted" ]; then \
		printf '以下 Go 文件需要执行 gofmt：\n%s\n' "$$unformatted"; \
		exit 1; \
	fi

vet:
	GOCACHE="$(GO_BUILD_CACHE)" go vet ./...

test:
	GOCACHE="$(GO_BUILD_CACHE)" go test -count=1 ./...

test-race:
	GOCACHE="$(GO_RACE_CACHE)" go test -race -count=1 ./...

verify-agent-contract:
	shasum -a 256 -c api/proto/agent/v1/SOURCE.sha256

web-install:
	cd web/dev-console && pnpm install --frozen-lockfile

web-dev:
	cd web/dev-console && pnpm dev

web-build:
	cd web/dev-console && pnpm build

verify-web: web-build

verify: verify-agent-contract fmt-check vet test test-race
