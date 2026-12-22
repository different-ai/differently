# Differently build and verification targets. `make verify` runs what CI's
# quick run does, with the race detector on; `make deep` starts the slow checks.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X github.com/different-ai/differently/internal/version.Version=$(VERSION) -X github.com/different-ai/differently/internal/version.Commit=$(COMMIT)
BINS    := differently-server differently
# Go build tags for `make build`, `build-linux` and `images`. The default (none)
# is the published build: opensandbox, daytona, freestyle, remote and devhost.
# GO_TAGS=experimental_adapters adds the other adapter kinds (docs/providers).
GO_TAGS ?=
EXPERIMENTAL_TAG := experimental_adapters
PG_PORT ?= 55432

.PHONY: build build-linux test test-fast deep test-stores test-postgres fmt-check vet vocabulary first-contact release-versions experimental sdk-test sdk-packages helm-lint compose-lint infra-validate verify dev demo images clean

build:
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -tags "$(GO_TAGS)" -ldflags "$(LDFLAGS)" -o bin/ $(addprefix ./cmd/,$(BINS))

build-linux:
	@for arch in amd64 arm64; do \
		mkdir -p bin/linux-$$arch; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -tags "$(GO_TAGS)" -ldflags "$(LDFLAGS)" -o bin/linux-$$arch/ $(addprefix ./cmd/,$(BINS)) || exit 1; \
	done

fmt-check:
	@out=$$(gofmt -l cmd internal pkg api); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# The second pass compiles and vets the tests that need a real stack or a live
# backend (test/e2e, the adapters' live tests). Nothing runs them here, so
# without it they can stop compiling unnoticed.
vet:
	go vet ./...
	go vet -tags "e2e live" ./...
	GOOS=js GOARCH=wasm go vet ./cmd/differently-loadsim ./internal/loadsim

test:
	go test -race -count=1 ./...

# The same tests without the race detector: what CI's quick run does, there
# shared between five runners (.github/scripts/go-test.sh).
test-fast:
	.github/scripts/go-test.sh all

# Starts the slow checks (.github/workflows/deep.yml) on GitHub for a branch
# or a tag: the race detector, Postgres, end to end, the kind clusters and the
# rest that no merge or release waits for. Needs gh.
#   make deep                    pre-release
#   make deep REF=v0.1.0-rc.12   a tag, or any branch that holds deep.yml
REF ?= pre-release
deep:
	gh workflow run deep.yml --ref $(REF)
	@echo "started: gh run list --workflow deep.yml --limit 1"

# The server acceptance scenarios on each store driver that needs no service.
# Their own packages run the store conformance suite as part of `test`.
STORE_DRIVERS := file sqlite
test-stores:
	@for d in $(STORE_DRIVERS); do \
		echo "acceptance scenarios on the $$d store"; \
		DIFFERENTLY_TEST_STORE=$$d go test -race -count=1 ./internal/server/ || exit 1; \
	done

# The adapter kinds outside the default build must keep compiling and passing
# their fake-server tests: build and vet everything with the tag, and test the
# packages whose files the tag changes. The others are the code `test` ran.
EXPERIMENTAL_FILES := {{.ImportPath}} {{.GoFiles}}{{.TestGoFiles}}{{.XTestGoFiles}}
experimental:
	go build -tags $(EXPERIMENTAL_TAG) ./...
	go vet -tags "$(EXPERIMENTAL_TAG) e2e live" ./...
	@pkgs=$$( { go list -f '$(EXPERIMENTAL_FILES)' ./...; go list -tags $(EXPERIMENTAL_TAG) -f '$(EXPERIMENTAL_FILES)' ./...; } | \
		sort | uniq -u | cut -d' ' -f1 | sort -u ); \
	[ -n "$$pkgs" ] || { echo "no package changes with -tags $(EXPERIMENTAL_TAG)"; exit 1; }; \
	echo go test -race -count=1 -tags $(EXPERIMENTAL_TAG) $$pkgs; \
	go test -race -count=1 -tags $(EXPERIMENTAL_TAG) $$pkgs

# Runs the store conformance suite and the server acceptance scenarios against
# Postgres. With DIFFERENTLY_TEST_POSTGRES_URL set it uses that database (each
# test gets its own schema); otherwise it starts a disposable container.
# The packages run one after another (-p 1): scheduler leadership is a single
# advisory lock per database. A missing database fails the run, never skips it.
# -p 1 also builds one package at a time, so the test binaries are built first,
# in parallel, with `true` standing in for running them.
PG_PKGS := ./internal/store/postgres/ ./internal/server/
PG_TEST := DIFFERENTLY_TEST_POSTGRES_REQUIRED=1 go test -race -count=1 -p 1 $(PG_PKGS)
test-postgres:
	go test -race -count=1 -exec true $(PG_PKGS)
ifdef DIFFERENTLY_TEST_POSTGRES_URL
	$(PG_TEST)
else
	@docker rm -f differently-pg-test >/dev/null 2>&1 || true
	docker run -d --rm --name differently-pg-test -p $(PG_PORT):5432 -e POSTGRES_PASSWORD=test postgres:17-alpine >/dev/null
	@for i in $$(seq 1 30); do docker exec differently-pg-test pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
	DIFFERENTLY_TEST_POSTGRES_URL=postgres://postgres:test@localhost:$(PG_PORT)/postgres?sslmode=disable $(PG_TEST); \
		status=$$?; docker rm -f differently-pg-test >/dev/null; exit $$status
endif

sdk-test:
	cd sdk/typescript && npm ci --no-audit --no-fund && npm test
	cd sdk/python && python3 -m unittest discover -s tests

# The packages npm and PyPI get, built into dist/sdk, installed into empty
# projects and used against a dev server. Publishes nothing. Not part of
# verify: it needs Python 3.10 or newer to build, and both registries.
sdk-packages:
	node --test test/sdk/publish-npm.test.mjs
	scripts/sdk-packages.sh dist/sdk
	test/sdk/check.sh dist/sdk

helm-lint:
	helm lint deploy/helm/differently
	@for f in deploy/helm/differently/ci/*.yaml; do \
		echo "helm template with $$f"; \
		helm template differently deploy/helm/differently -f $$f >/dev/null || exit 1; \
	done
	sh test/helm/default-storage.sh
	helm lint examples/stacks/notes
	go run ./cmd/differently chart check examples/stacks/notes
	helm lint test/stacks/hello
	go run ./cmd/differently chart check test/stacks/hello

verify: fmt-check vet vocabulary first-contact release-versions test test-stores experimental sdk-test helm-lint compose-lint

# The Terraform files `differently cloud render` writes for the example files
# (its own networks, and existing ones), and the recipes of the stack charts
# on ECS, Cloud Run and Container Apps (the goldens of internal/platform/ecs,
# cloudrun and containerapps; for Container Apps also a target's
# environment), and each target's health job (internal/platform/healthjob):
# tofu fmt style, then init (no backend, no cloud) and validate
# against the pinned providers. Needs OpenTofu; not part of verify. The Go
# tests already check that the committed files match what the example renders.
INFRA_MODULES = $(sort $(dir $(wildcard examples/infrastructure/infra*/*/main.tf examples/infrastructure/*/infra/*/main.tf internal/platform/ecs/testdata/*/main.tf internal/platform/cloudrun/testdata/*/main.tf internal/platform/containerapps/testdata/*/main.tf internal/platform/healthjob/testdata/*/main.tf)))
# TF_TOOL=terraform runs the same check with Terraform.
TF_TOOL ?= tofu
infra-validate:
	tofu fmt -check -recursive examples/infrastructure internal/platform/ecs/testdata internal/platform/cloudrun/testdata internal/platform/containerapps/testdata internal/platform/healthjob/testdata
	for dir in $(INFRA_MODULES); do \
		$(TF_TOOL) -chdir=$$dir init -backend=false -input=false -no-color >/dev/null && \
		$(TF_TOOL) -chdir=$$dir validate -no-color || exit 1; \
	done

dev: build
	./bin/differently-server --dev

# Mock providers and generated traffic: open the printed presenter page, and
# the console's Live routing page (it prints how) for the audience.
demo: build
	./bin/differently-server --demo

images:
	docker build -f build/server.Dockerfile --build-arg GO_TAGS=$(GO_TAGS) -t ghcr.io/different-ai/differently-server:$(VERSION) .
	docker build -f build/cli.Dockerfile -t ghcr.io/different-ai/differently-cli:$(VERSION) .
	docker build -f build/console.Dockerfile -t ghcr.io/different-ai/differently-console:$(VERSION) .
	docker build -f build/updater.Dockerfile -t ghcr.io/different-ai/differently-updater:$(VERSION) .
	for cloud in aws gcp azure; do \
		docker build -f build/updater.Dockerfile --target $$cloud -t ghcr.io/different-ai/differently-updater:$(VERSION)-$$cloud . || exit 1; \
	done

clean:
	rm -rf bin dist

# --- End-to-end tests: the real stack on any Docker host --------------------
#   make e2e-prepare e2e-up e2e e2e-down
# Set DOCKER_CONTEXT to choose the Docker host.
E2E_COMPOSE := test/e2e/compose.yaml

.PHONY: e2e-prepare e2e-up e2e e2e-down

e2e-prepare:
	docker build -q -f build/server.Dockerfile -t differently-server:e2e . >/dev/null
	docker pull -q opensandbox/execd:release-1.2.0 >/dev/null
	docker pull -q debian:bookworm-slim >/dev/null
	docker pull -q python:3.12-slim >/dev/null

e2e-up:
	docker compose -f $(E2E_COMPOSE) up -d --force-recreate --wait

e2e:
	DIFFERENTLY_E2E_COMPOSE=$(CURDIR)/$(E2E_COMPOSE) go test -tags e2e -count=1 -v -timeout 20m ./test/e2e/

e2e-down:
	docker compose -f $(E2E_COMPOSE) down -v

# --- The stack people install: deploy/compose on any Docker host ------------
# test/compose/check.sh starts deploy/compose/compose.yaml the way
# docs/deploy/docker.md says and runs one sandbox through it.
#   make compose-lint          the part that needs no Docker (in `make verify`)
#   make compose-check         with the published image the file names
#   make compose-check-built   with the server image built from this checkout
#                              (COMPOSE_CHECK_FLAGS=--gvisor on a host with runsc)
#   make up-check-built        `differently up` on this Docker host, with the
#                              CLI and the image built from this checkout
#                              (UP_CHECK_FLAGS=--gvisor on a host with runsc)
.PHONY: compose-check compose-check-built up-check-built ingress-check opensandbox-cluster-check

# Stacks on a real cluster: test/stacks/check.sh creates a kind cluster,
# deploys the chart in test/stacks/hello with `differently apply`, changes
# it, updates it, fails a migration and deletes the cluster.
#   make stacks-check                       on a kind cluster of its own
#   KUBE_CONTEXT=name make stacks-check     on a cluster you already have
.PHONY: stacks-check
stacks-check:
	test/stacks/check.sh

# The S3 gateway of a managed bucket on Azure, against Azurite, the Azure
# Storage emulator: Versity Gateway as Differently runs it, in front of a
# container, through S3 and the Blob API (test/buckets). Needs Docker.
.PHONY: bucket-gateway-check
bucket-gateway-check:
	test/buckets/azure-gateway.sh

# The docs and the screens use the words in docs/vocabulary.md.
vocabulary:
	test/vocabulary/check.sh

# The pages people and agents read first start with sandboxes, and none says
# one server needs a database.
first-contact:
	test/first-contact/check.sh

# The files that name the current release (scripts/release-prep.sh --files)
# all name the chart's appVersion, and the changelog and the readiness page
# have its sections. scripts/release-prep.sh vX.Y.Z-rc.N makes those edits.
release-versions:
	scripts/release-prep.sh --check

compose-lint:
	test/compose/check.sh --static

compose-check:
	test/compose/check.sh

# The ingress Differently installs, on a local kind cluster it creates and
# deletes: needs docker, kind, helm and kubectl.
ingress-check:
	test/ingress/check.sh

# A private sandbox pool inside one cluster, on a local kind cluster it
# creates and deletes: OpenSandbox from `differently cloud opensandbox`, the
# chart and server image from this checkout, and a sandbox that runs a
# command. Needs docker, kind, helm, kubectl and jq.
opensandbox-cluster-check:
	test/opensandbox/cluster-check.sh

compose-check-built:
	docker build -q -f build/server.Dockerfile -t differently-server:compose-check . >/dev/null
	DIFFERENTLY_IMAGE=differently-server DIFFERENTLY_VERSION=compose-check test/compose/check.sh $(COMPOSE_CHECK_FLAGS)

# The server image holds the CLI too, which runs on this host when that is
# Linux. Elsewhere the CLI is built here.
up-check-built:
	docker build -q -f build/server.Dockerfile -t differently-server:compose-check . >/dev/null
	@if [ "$$(uname -s)" = Linux ]; then \
		mkdir -p bin && docker create --name differently-up-check-cli differently-server:compose-check >/dev/null && \
		docker cp differently-up-check-cli:/usr/local/bin/differently bin/differently && \
		docker container rm differently-up-check-cli >/dev/null; \
	else $(MAKE) build; fi
	DIFFERENTLY_IMAGE=differently-server DIFFERENTLY_VERSION=compose-check test/up/check.sh bin $(UP_CHECK_FLAGS)
