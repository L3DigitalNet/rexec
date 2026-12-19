GO_FILES := $(shell find . -type f -name '*.go' -not -path './vendor/*' -not -path './.tools/*')
GO_PACKAGES := $(shell go list ./... 2>/dev/null)
GOLANGCI_LINT := .tools/bin/golangci-lint
GOLANGCI_LINT_VERSION := v2.15.0
# golangci-lint keys cache entries by absolute source path. On the shared
# worker, its user-wide default can mix findings from concurrent checkouts.
# Keep this cache inside the checkout; callers may override it explicitly.
GOLANGCI_LINT_CACHE ?= $(abspath .tools/cache/golangci-lint)
VERSION ?= $(shell git describe --tags --always --dirty)
RELEASE_PLATFORMS := linux/amd64 darwin/arm64
RELEASE_BINARIES = $(foreach platform,$(RELEASE_PLATFORMS),rexec-$(VERSION)-$(subst /,-,$(platform)))
WORKER_INSTALLER = rexec-$(VERSION)-worker-debian13-amd64.sh
WORKER_MANIFEST = rexec-$(VERSION)-worker.manifest

.PHONY: go-tools go-format go-format-check go-vet go-lint go-test go-build go-audit go-mod-check go-check go-release-build build

.DEFAULT_GOAL := go-tools

.PHONY: docs-check
docs-check:
	bash testdata/docs-check.sh

go-tools:
	mkdir -p .tools/bin
	curl --fail --location --silent --show-error \
		https://raw.githubusercontent.com/golangci/golangci-lint/$(GOLANGCI_LINT_VERSION)/install.sh \
		| sh -s -- -b .tools/bin $(GOLANGCI_LINT_VERSION)

go-format:
	@if [ -n "$(GO_FILES)" ]; then gofmt -w $(GO_FILES); fi

go-format-check:
	@if [ -n "$(GO_FILES)" ]; then \
		files="$$(gofmt -l $(GO_FILES))"; \
		if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi; \
	fi

go-vet:
	@if [ -n "$(GO_PACKAGES)" ]; then go vet ./...; else echo "No Go packages yet; vet skipped."; fi

go-lint: $(GOLANGCI_LINT)
	@if [ -n "$(GO_PACKAGES)" ]; then mkdir -p "$(GOLANGCI_LINT_CACHE)" && GOLANGCI_LINT_CACHE="$(GOLANGCI_LINT_CACHE)" $(GOLANGCI_LINT) run ./...; else echo "No Go packages yet; lint skipped."; fi

$(GOLANGCI_LINT):
	$(MAKE) go-tools

go-test:
	@if [ -n "$(GO_PACKAGES)" ]; then go test -race -cover ./...; else echo "No Go packages yet; tests skipped."; fi

go-build:
	@if [ -n "$(GO_PACKAGES)" ]; then go build ./...; else echo "No Go packages yet; build skipped."; fi

go-audit:
	@if [ -n "$(GO_PACKAGES)" ]; then go tool govulncheck ./...; else echo "No Go packages yet; vulnerability scan skipped."; fi

go-mod-check:
	go mod tidy -diff
	go mod verify

go-check: go-format-check go-mod-check go-vet go-lint go-test go-build go-audit

go-release-build:
	@mkdir -p dist
	@for platform in $(RELEASE_PLATFORMS); do \
		goos="$${platform%/*}"; \
		goarch="$${platform#*/}"; \
		echo "Building $$goos/$$goarch..."; \
		CGO_ENABLED=0 GOOS="$$goos" GOARCH="$$goarch" \
			go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" \
			-o "dist/rexec-$(VERSION)-$$goos-$$goarch" ./cmd/rexec || exit 1; \
	done
	bash scripts/release-notices.sh $(RELEASE_PLATFORMS) > dist/NOTICES.txt
	cp scripts/install-worker.sh dist/$(WORKER_INSTALLER)
	bash scripts/install-worker.sh --manifest > dist/$(WORKER_MANIFEST)
	cd dist && sha256sum $(RELEASE_BINARIES) $(WORKER_INSTALLER) $(WORKER_MANIFEST) NOTICES.txt > SHA256SUMS

.PHONY: worker-check
worker-check: go-release-build
	cd dist && sha256sum --check SHA256SUMS
	bash testdata/release-workflow-test.sh
	docker run --rm --platform linux/amd64 \
		-v "$(CURDIR)/dist/$(WORKER_INSTALLER):/installer:ro" \
		-v "$(CURDIR)/dist/$(WORKER_MANIFEST):/expected:ro" \
		-v "$(CURDIR)/dist/rexec-$(VERSION)-linux-amd64:/client:ro" \
		-v "$(CURDIR)/testdata/worker-smoke.sh:/smoke:ro" \
		debian:13-slim@sha256:353279db7fe205451ab3aaf24621c31ce51c344b72fc8a1e9e8003dc03833747 bash /smoke

# build produces a stable-path binary (bin/rexec) for local installs, e.g.
# symlinking into ~/.local/bin; use go-release-build for versioned,
# multi-platform release artifacts.
build:
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/rexec ./cmd/rexec

.PHONY: loopback-check
loopback-check:
	test -x /usr/sbin/sshd
	go test -tags=loopback -count=1 -timeout=15m -v ./internal/sshtest
	go test -tags=loopback -count=1 -timeout=15m -v -run 'Test(MuxLoopback|LoopbackMux)' ./internal/remote ./cmd/rexec
