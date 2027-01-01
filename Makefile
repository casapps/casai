PROJECT_NAME := $(shell sed -n 's/^project_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(PROJECT_NAME),)
PROJECT_NAME := $(shell git remote get-url origin 2>/dev/null | sed -E 's|.*/([^/]+)$$|\1|; s|\.git$$||' || basename "$$(pwd)")
endif
PROJECT_ORG := $(shell sed -n 's/^project_org:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(PROJECT_ORG),)
PROJECT_ORG := $(shell git remote get-url origin 2>/dev/null | sed -E 's|.*/([^/]+)/[^/]+(\.git)?$$|\1|' || basename "$$(dirname "$$(pwd)")")
endif
INTERNAL_NAME := $(shell sed -n 's/^internal_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(INTERNAL_NAME),)
INTERNAL_NAME := $(PROJECT_NAME)
endif
MAINTAINER_NAME := $(shell sed -n 's/^maintainer_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
MAINTAINER_NAME := $(if $(MAINTAINER_NAME),$(MAINTAINER_NAME),$(PROJECT_ORG))
MAINTAINER_EMAIL := $(shell sed -n 's/^maintainer_email:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
MAINTAINER_LABEL := $(if $(MAINTAINER_EMAIL),$(MAINTAINER_NAME) <$(MAINTAINER_EMAIL)>,$(MAINTAINER_NAME))
DISTRIBUTION_LICENSE := $(shell sed -n 's/^distribution_license:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
DISTRIBUTION_LICENSE := $(if $(DISTRIBUTION_LICENSE),$(DISTRIBUTION_LICENSE),GPL-3.0-or-later)
DOCS_URL ?= https://github.com/$(PROJECT_ORG)/$(PROJECT_NAME)/tree/main/docs

VERSION ?= $(shell version=; [ -r release.txt ] && version=$$(tr -d '[:space:]' < release.txt); if [ -n "$$version" ]; then echo "$$version"; else git rev-parse --short=7 HEAD 2>/dev/null || echo devel; fi)
BUILD_EPOCH := $(shell date -u +%s)
BUILD_DATE := $(shell date -u -d @$(BUILD_EPOCH) +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || date -u -r $(BUILD_EPOCH) +"%Y-%m-%dT%H:%M:%SZ")
COMMIT_ID := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo N/A)
IDEA_OFFICIAL_SITE := $(shell sed -n 's/^official_site:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
OFFICIAL_SITE := $(shell if [ -f site.txt ]; then head -n 1 site.txt; elif [ -n '$(IDEA_OFFICIAL_SITE)' ]; then printf '%s' '$(IDEA_OFFICIAL_SITE)'; else printf '%s' "$${OFFICIAL_SITE:-}"; fi)

LDFLAGS := -s -w \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_LDFLAGS := \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_GCFLAGS := all=-N -l

TMP_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.local/tmp)
PROJECT_TMP_DIR ?= $(TMP_ROOT)/$(PROJECT_ORG)/$(INTERNAL_NAME)
BINDIR = $(PROJECT_TMP_DIR)/go/bin
RELDIR = $(PROJECT_TMP_DIR)/go/release
GO_CACHE ?= $(PROJECT_TMP_DIR)/go/mod
GO_BUILD ?= $(PROJECT_TMP_DIR)/go/build
GO_BUILD_MAX_MB ?= 20480
TRIM_GO_BUILD = { [ $$(du -sm "$$GOCACHE" | cut -f1) -lt $(GO_BUILD_MAX_MB) ] || go clean -cache; }

PLATFORMS ?= linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64,freebsd/amd64,freebsd/arm64
REGISTRY ?= ghcr.io/$(shell printf '%s' '$(PROJECT_ORG)/$(INTERNAL_NAME)' | tr '[:upper:]' '[:lower:]')
DOCKER_MEM ?= 8g
DOCKER_CPUS ?= 2
DOCKER_CPU_SHARES ?= 256
DOCKER_TIMEOUT ?= 3600
COVERAGE_MINIMUM ?= $(shell sed -n 's/^coverage_minimum:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
COVERAGE_MINIMUM := $(if $(COVERAGE_MINIMUM),$(COVERAGE_MINIMUM),60)

GO_DOCKER_RUN := timeout -k 30 $(DOCKER_TIMEOUT) docker run --rm --no-healthcheck \
	--name $(PROJECT_NAME)-$$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8) \
	--memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) \
	-v $(PWD):/app \
	-v $(PROJECT_TMP_DIR):$(PROJECT_TMP_DIR) \
	-v $(GO_CACHE):/usr/local/share/go/pkg/mod \
	-v $(GO_BUILD):/usr/local/share/go/cache \
	-w /app \
	-e PROJECT_TMP_DIR=$(PROJECT_TMP_DIR) \
	-e GOMODCACHE=/usr/local/share/go/pkg/mod \
	-e GOCACHE=/usr/local/share/go/cache \
	-e CGO_ENABLED=0 \
	-e GOFLAGS=-buildvcs=false
GO_DOCKER := $(GO_DOCKER_RUN) casjaysdev/go:latest

.DEFAULT_GOAL := help
.PHONY: build release docker test clean help

build: clean
	@mkdir -p $(BINDIR) $(GO_CACHE) $(GO_BUILD)
	@$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(DEBUG_LDFLAGS)" -e BUILD_GCFLAGS="$(DEBUG_GCFLAGS)" casjaysdev/go:latest sh -c ' \
		set -e; \
		$(TRIM_GO_BUILD); \
		go mod tidy; \
		go mod download all; \
		GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME) ./src; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
		done'

release:
	@mkdir -p $(RELDIR) $(GO_CACHE) $(GO_BUILD)
	@rm -rf -- "$(RELDIR)"
	@mkdir -p $(RELDIR)
	@$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(LDFLAGS)" casjaysdev/go:latest sh -c ' \
		set -e; \
		$(TRIM_GO_BUILD); \
		go mod tidy; \
		go mod download all; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o $(RELDIR)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			CASAI_RELEASE_GOOS=$$OS CASAI_RELEASE_GOARCH=$$ARCH CASAI_RELEASE_BINARY=$(RELDIR)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=releasecheck -v ./src/staticlink; \
		done'
	@printf '%s\n' '$(VERSION)' > $(RELDIR)/version.txt
	@tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='.forgejo' \
		--exclude='.claude/settings.local.json' --exclude='.claude/*.lock' --exclude='.claude/backups' \
		--exclude='.claude/cache' --exclude='.claude/history.jsonl' --exclude='.cursor/settings.json' \
		--exclude='.windsurf/settings.json' --exclude='CLAUDE.local.md' --exclude='./volumes' \
		--exclude='./src/server/server.db' --exclude='./src/server/server.db-wal' --exclude='./src/server/server.db-shm' \
		--exclude='binaries' --exclude='releases' --exclude='*.tar.gz' \
		-czf $(RELDIR)/$(PROJECT_NAME)-$(VERSION)-source.tar.gz .
	@$(GO_DOCKER) cyclonedx-gomod app -json -output "$(RELDIR)/$(PROJECT_NAME)-bom.json" -main src .
	@$(GO_DOCKER) sh -c 'cd "$(RELDIR)" && files="$$(ls)" && sha256sum $$files > sha256.txt && sha512sum $$files > sha512.txt'

docker:
	@mkdir -p $(GO_CACHE) $(GO_BUILD)
	@docker buildx version >/dev/null 2>&1 || { echo "docker buildx is required" >&2; exit 69; }
	@docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
	@docker buildx build -f docker/Dockerfile --load \
		--build-arg VERSION="$(VERSION)" --build-arg BUILD_DATE="$(BUILD_DATE)" \
		--build-arg BUILD_EPOCH="$(BUILD_EPOCH)" --build-arg COMMIT_ID="$(COMMIT_ID)" \
		--build-arg PROJECT_ORG="$(PROJECT_ORG)" --build-arg PROJECT_NAME="$(PROJECT_NAME)" \
		--build-arg OFFICIAL_SITE="$(OFFICIAL_SITE)" \
		--annotation "index:maintainer=$(MAINTAINER_LABEL)" \
		--annotation "index:org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--annotation "index:org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--annotation "index:org.opencontainers.image.title=$(PROJECT_NAME)" \
		--annotation "index:org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--annotation "index:org.opencontainers.image.description=$(PROJECT_NAME) - General-purpose AI coding assistant" \
		--annotation "index:org.opencontainers.image.licenses=$(DISTRIBUTION_LICENSE)" \
		--annotation "index:org.opencontainers.image.created=$(BUILD_DATE)" \
		--annotation "index:org.opencontainers.image.version=$(VERSION)" \
		--annotation "index:org.opencontainers.image.schema-version=$(VERSION)" \
		--annotation "index:org.opencontainers.image.revision=$(COMMIT_ID)" \
		--annotation "index:org.opencontainers.image.url=https://github.com/$(PROJECT_ORG)/$(PROJECT_NAME)" \
		--annotation "index:org.opencontainers.image.source=https://github.com/$(PROJECT_ORG)/$(PROJECT_NAME)" \
		--annotation "index:org.opencontainers.image.documentation=$(DOCS_URL)" \
		--annotation "index:org.opencontainers.image.vcs-type=Git" \
		--annotation "index:com.github.containers.toolbox=false" \
		-t $(REGISTRY):$(VERSION) -t $(REGISTRY):latest .
	@docker run --rm --entrypoint sh $(REGISTRY):$(VERSION) -c 'for c in bash curl tini; do command -v "$$c" || exit 1; done'
	@set -eu; \
		name="$(PROJECT_NAME)-image-check-$$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)"; \
		docker run --detach --rm --name "$$name" $(REGISTRY):$(VERSION) >/dev/null; \
		trap 'docker stop "$$name" >/dev/null 2>&1 || true' 0 HUP INT TERM; \
		attempt=0; \
		while [ "$$attempt" -lt 90 ]; do \
			status=$$(docker inspect --format '{{.State.Health.Status}}' "$$name" 2>/dev/null || true); \
			if [ "$$status" = healthy ]; then exit 0; fi; \
			if [ "$$status" = unhealthy ]; then echo "image health check failed" >&2; exit 1; fi; \
			attempt=$$((attempt + 1)); sleep 2; \
		done; \
		echo "image did not become healthy within 180 seconds" >&2; exit 1

test:
	@mkdir -p $(GO_CACHE) $(GO_BUILD) $(PROJECT_TMP_DIR)/runs
	@$(GO_DOCKER_RUN) casjaysdev/go:latest sh -c ' \
		set -e; \
		$(TRIM_GO_BUILD); \
		go mod download; \
		linux_deps=$$(GOOS=linux GOARCH=amd64 go list -deps ./src); \
		if printf "%s\n" "$$linux_deps" | grep -Eq "(^|/)goffi$$"; then echo "Linux GUI dependency graph must not contain goffi" >&2; exit 1; fi; \
		unformatted=$$(gofmt -l .); if [ -n "$$unformatted" ]; then printf "Unformatted Go files:\\n%s\\n" "$$unformatted" >&2; exit 1; fi; \
		golangci-lint run ./...; \
		go vet ./...; \
		staticcheck ./...; \
		GOMEMLIMIT=4GiB govulncheck ./...; \
		if ls tests/*.sh >/dev/null 2>&1; then shellcheck -x tests/*.sh && shfmt -d -i 2 -ci tests/*.sh; fi; \
		mkdir -p "$(PROJECT_TMP_DIR)/runs"; \
		COVDIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
		mkdir -p "$$COVDIR/data"; \
		TMPDIR="$$COVDIR" go test -v -cover ./... -args -test.gocoverdir="$$COVDIR/data"; \
		go tool covdata textfmt -i="$$COVDIR/data" -o="$$COVDIR/coverage.out"; \
		coverage=$$(go tool cover -func="$$COVDIR/coverage.out" | awk "/^total:/ {gsub(\"%\",\"\",\$$3); print \$$3}"); \
		echo "Coverage: $$coverage% (minimum $(COVERAGE_MINIMUM)%)"; \
		awk -v actual="$$coverage" -v minimum="$(COVERAGE_MINIMUM)" "BEGIN { if (actual < minimum) exit 1 }"; \
		rm -rf -- "$$COVDIR"'
	@./tests/run_tests.sh
	@./tests/gui_smoke_test.sh

clean:
	@rm -rf -- "$(BINDIR)" "$(RELDIR)"

help:
	@echo "Targets:"
	@echo "  build    Debug binary for all platforms, to $(BINDIR)/"
	@echo "  test     Lint, vulnerability scan, unit tests, coverage and X11/Wayland GUI checks"
	@echo "  release  Production binaries, source archive, SBOM and checksums to $(RELDIR)/"
	@echo "  docker   Build the local-platform container image without pushing"
	@echo "  clean    Remove generated binaries and release files under the project temp root"
	@echo "  help     Show this list"
