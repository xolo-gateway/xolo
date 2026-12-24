SHELL := /bin/bash

GIT_SHORT_VERSION ?= $(shell git describe --tags --abbrev=8 --always)
GIT_LONG_VERSION ?= $(shell git describe --tags --abbrev=8 --dirty --always --long)
LDFLAGS ?= -w -s \
	-X 'github.com/xolo-gateway/xolo/internal/build.ShortVersion=$(GIT_SHORT_VERSION)' \
	-X 'github.com/xolo-gateway/xolo/internal/build.LongVersion=$(GIT_LONG_VERSION)'

GCFLAGS ?= -trimpath=$(PWD)
ASMFLAGS ?= -trimpath=$(PWD) \

CI_EVENT ?= push

# Pinned so `make generate` is reproducible: an unpinned `npx @tailwindcss/cli`
# resolves to whatever is latest on npm, which makes the `generated` CI job
# fail on a Tailwind release rather than on an actual stale file. Keep in sync
# with the `tailwindcss` version in package.json.
TAILWIND_VERSION ?= 4.2.1

RELEASE_CHANNEL ?= $(shell git rev-parse --abbrev-ref HEAD)
COMMIT_TIMESTAMP = $(shell git show -s --format=%ct)
RELEASE_VERSION ?= $(shell TZ=Europe/Paris date -d "@$(COMMIT_TIMESTAMP)" +%Y.%-m.%-d)-$(RELEASE_CHANNEL).$(shell date -d "@${COMMIT_TIMESTAMP}" +%-H%M).$(shell git rev-parse --short HEAD)

GORELEASER_ARGS ?= release --snapshot --clean

watch: .env tools/modd/bin/modd
	tools/modd/bin/modd

run-with-env: .env
	( set -o allexport && source .env && set +o allexport && $(value CMD))

build: assistant-assets build-server build-migrate build-adoption build-frontend all-plugins

# The server embeds these files: they have to be there first, with make -j too.
ifneq ($(filter build,$(MAKECMDGOALS)),)
build-server: | assistant-assets
endif

all-plugins: cleanup-plugins $(foreach plugin,$(shell find ./plugins/ -mindepth 1 -maxdepth 1 -type d -not -name internal -printf '%f\n'), plugin-$(plugin))

cleanup-plugins:
	rm -rf bin/plugins/*

plugin-%:
	CGO_ENABLED=0 \
		go build \
			-ldflags "$(LDFLAGS)" \
			-gcflags "$(GCFLAGS)" \
			-asmflags "$(ASMFLAGS)" \
			-o bin/plugins/$* \
			./plugins/$*/

# indecis computes the pseudonymizer's entities with Go's portable SIMD:
# without it, a 500-token text takes about twice as long.
plugin-pseudonymizer: export GOEXPERIMENT = simd

build-%: generate
	CGO_ENABLED=0 \
		go build \
			-ldflags "$(LDFLAGS)" \
			-gcflags "$(GCFLAGS)" \
			-asmflags "$(ASMFLAGS)" \
			-o ./bin/$* ./cmd/$*

# What the design assistant of the pipeline editor runs in the browser: a shell
# and the commands of cmd/pipeline-check, as WebAssembly modules. A server built
# without them works, and offers no assistant.
.PHONY: assistant-assets
assistant-assets:
	misc/assistant/build.sh

# Runs these commands in that shell, under Node.
.PHONY: test-assistant
test-assistant: assistant-assets
	node --test misc/assistant/*.test.mjs

purge:
	rm -rf *.sqlite* index.bleve

.PHONY: test
test:
	go test ./...
	cd pkg/pluginsdk && go test ./...

# Lints both Go modules with golangci-lint, the linters CI runs (see
# .golangci.yml). Needs golangci-lint in the PATH.
.PHONY: lint
lint:
	golangci-lint run ./...
	cd pkg/pluginsdk && golangci-lint run ./...

# Runs the store suite against both backends. PostgreSQL is provided by a
# throwaway testcontainers instance, so a running Docker daemon is required.
# Set XOLO_TEST_POSTGRES_DSN to target an existing server instead.
.PHONY: test-integration
test-integration:
	go test -tags integration -timeout 15m ./internal/adapter/gorm/...

# End-to-end suite: builds the server and the pseudonymizer plugin from the
# working tree, seeds a throwaway SQLite database, starts the server against a
# fake OpenAI-compatible provider and drives it over HTTP. Needs network access
# the first time to fetch the go-anon NER model (cached under ~/.cache/go-anon).
.PHONY: test-e2e
test-e2e:
	go test -tags e2e -timeout 20m -count=1 ./test/e2e/...

# Generates a SQLite database populated with coherent fake data for E2E tests.
# See cmd/seed/README.md for the catalog of the generated fixture.
SEED_DSN ?= e2e.sqlite
SEED_DAYS ?= 90
.PHONY: seed
seed:
	go run ./cmd/seed -dsn $(SEED_DSN) -days $(SEED_DAYS) -force

# Builds docs/ with the documentation site's own toolchain (Zensical, strict
# mode, all languages), so a broken link or anchor fails here instead of in the
# xolo-gateway/docs publication triggered after a merge or a release. The docs
# repository is cloned under tools/ and refreshed on each run; point DOCS_DIR
# at an existing clone to test local changes to it. Needs Python 3.10+.
DOCS_REPOSITORY ?= https://github.com/xolo-gateway/docs.git
DOCS_REF ?= main
DOCS_DIR ?= $(CURDIR)/tools/docs
.PHONY: docs-check
docs-check:
	@if [ "$(DOCS_DIR)" = "$(CURDIR)/tools/docs" ]; then \
		if [ ! -d "$(DOCS_DIR)/.git" ]; then \
			git clone --depth 1 --branch "$(DOCS_REF)" "$(DOCS_REPOSITORY)" "$(DOCS_DIR)"; \
		else \
			git -C "$(DOCS_DIR)" fetch --depth 1 origin "$(DOCS_REF)" && \
			git -C "$(DOCS_DIR)" checkout --quiet --detach FETCH_HEAD; \
		fi; \
	fi
	$(MAKE) -C "$(DOCS_DIR)" prepare-source check-all \
		XOLO_SOURCE="$(CURDIR)" \
		XOLO_REF="$(shell git rev-parse HEAD)"

build-frontend: frontend/node_modules
	cd frontend && npm run build

frontend/node_modules: frontend/package.json frontend/package-lock.json
	cd frontend && npm ci
	touch frontend/node_modules

# Unit tests of the modules of the editor that need no browser (Node 22.18+,
# which runs TypeScript as is).
.PHONY: test-frontend
test-frontend: frontend/node_modules
	cd frontend && npm test

generate: tools/templ/bin/templ node_modules
	tools/templ/bin/templ generate
	npx @tailwindcss/cli@$(TAILWIND_VERSION) -i misc/tailwind/templui.css -o internal/http/handler/webui/common/assets/templui.css

# `@import "tailwindcss"` dans misc/tailwind/templui.css est résolu depuis
# node_modules : le CLI récupéré par `npx` n'embarque pas le paquet lui-même.
node_modules: package.json package-lock.json
	npm ci
	touch node_modules

bin/templ: tools/templ/bin/templ
	mkdir -p bin
	ln -fs $(PWD)/tools/templ/bin/templ bin/templ

tools/templ/bin/templ:
	mkdir -p tools/templ/bin
	GOBIN=$(PWD)/tools/templ/bin go install github.com/a-h/templ/cmd/templ@v0.3.1001

tools/modd/bin/modd:
	mkdir -p tools/modd/bin
	GOBIN=$(PWD)/tools/modd/bin go install github.com/cortesi/modd/cmd/modd@latest

tools/act/bin/act:
	mkdir -p tools/act/bin
	cd tools/act && curl https://raw.githubusercontent.com/nektos/act/master/install.sh | bash -

ci: tools/act/bin/act
	tools/act/bin/act $(CI_EVENT)

tools/goreleaser/bin/goreleaser:
	mkdir -p tools/goreleaser/bin
	GOBIN=$(PWD)/tools/goreleaser/bin go install github.com/goreleaser/goreleaser/v2@latest

tools/templui/bin/templui:
	mkdir -p tools/templui/bin
	GOBIN=$(PWD)/tools/templui/bin go install github.com/templui/templui/cmd/templui@latest

goreleaser: tools/goreleaser/bin/goreleaser
	REPO_OWNER=$(shell whoami) tools/goreleaser/bin/goreleaser $(GORELEASER_ARGS)

# Builds the RPM and Debian packages of the working tree under dist/, without
# the Docker image.
.PHONY: packages
packages: tools/goreleaser/bin/goreleaser
	REPO_OWNER=$(shell whoami) tools/goreleaser/bin/goreleaser release --snapshot --clean --skip=docker

# Installs the packages found under dist/ on RHEL 10, RHEL 9, Debian 13 and
# Debian 12, each in a privileged container booted on systemd, and checks the
# service there (see misc/packaging/README.md). Needs Docker.
.PHONY: test-packages
test-packages:
	misc/packaging/test.sh dist

.env:
	cp .env.dist .env

tools/protoc-gen-go/bin/protoc-gen-go:
	mkdir -p tools/protoc-gen-go/bin
	GOBIN=$(PWD)/tools/protoc-gen-go/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12

tools/protoc-gen-go-grpc/bin/protoc-gen-go-grpc:
	mkdir -p tools/protoc-gen-go-grpc/bin
	GOBIN=$(PWD)/tools/protoc-gen-go-grpc/bin go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

generate-proto: tools/protoc-gen-go/bin/protoc-gen-go tools/protoc-gen-go-grpc/bin/protoc-gen-go-grpc
	PATH=$(PWD)/tools/protoc-gen-go/bin:$(PWD)/tools/protoc-gen-go-grpc/bin:$(PATH) \
	protoc \
		--go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		pkg/pluginsdk/proto/plugin.proto

include misc/*/*.mk

