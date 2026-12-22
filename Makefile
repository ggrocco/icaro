BIN      ?= bin/icaro
PKG      := ./...
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X icaro/internal/cli.version=$(VERSION)

.PHONY: build web web-test test test-integration lint generate fmt tidy upgrade clean release

build:
	CGO_ENABLED=0 go build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/icaro

# Builds the React UI into web/dist, which the binary embeds.
web:
	cd web && npm ci && npm run build

web-test:
	cd web && npm run typecheck && npm test

test:
	go test -race -count=1 $(PKG)

# Needs a Docker daemon; set ICARO_TEST_POSTGRES_DSN to also run the Postgres matrix.
# CI passes COVERFLAGS to gate the Docker adapter's coverage (ADR 0025).
test-integration:
	go test -race -count=1 -tags integration $(COVERFLAGS) $(PKG)

# Coverage of the whole test suite, not only unit tests (needs Docker; set
# ICARO_TEST_POSTGRES_DSN to include the Postgres matrix). Test binaries
# write to coverage/unit and coverage/integration; every icaro binary the
# suites build or launch writes to coverage/bin through GOCOVERDIR. The
# edge packages that unit tests barely reach are printed per suite.
COVERDIR   ?= $(CURDIR)/coverage
COVERPKG   := icaro/...
COVER_EDGE := icaro/internal/cli,icaro/internal/app,icaro/internal/container/docker

.PHONY: cover-e2e
cover-e2e:
	rm -rf $(COVERDIR) && mkdir -p $(COVERDIR)/unit $(COVERDIR)/integration $(COVERDIR)/bin
	CGO_ENABLED=0 go build -cover -coverpkg=$(COVERPKG) -ldflags '$(LDFLAGS)' -o $(COVERDIR)/icaro ./cmd/icaro
	go test -count=1 -cover -coverpkg=$(COVERPKG) $(PKG) -args -test.gocoverdir=$(COVERDIR)/unit
	GOCOVERDIR=$(COVERDIR)/bin go test -count=1 -tags integration -cover -coverpkg=$(COVERPKG) $(PKG) -args -test.gocoverdir=$(COVERDIR)/integration
	GOCOVERDIR=$(COVERDIR)/bin ICARO_E2E_BIN=$(COVERDIR)/icaro go test -count=1 -tags e2e ./hack/e2e ./hack/quickstart
	@echo "== unit";             go tool covdata percent -i=$(COVERDIR)/unit -pkg=$(COVER_EDGE)
	@echo "== unit+integration"; go tool covdata percent -i=$(COVERDIR)/unit,$(COVERDIR)/integration -pkg=$(COVER_EDGE)
	@echo "== all suites";       go tool covdata percent -i=$(COVERDIR)/unit,$(COVERDIR)/integration,$(COVERDIR)/bin -pkg=$(COVER_EDGE)
	go tool covdata textfmt -i=$(COVERDIR)/unit,$(COVERDIR)/integration,$(COVERDIR)/bin -o $(COVERDIR)/all.out
	@echo "merged profile: $(COVERDIR)/all.out (go tool cover -html=$(COVERDIR)/all.out)"

# Mutation testing (ADR 0059). Gremlins is pinned and run through go run, so it
# is not a module dependency; StrykerJS is a web devDependency. The full suite
# (mutation) is slow and only reports. The -diff targets are what CI runs on a
# pull request: only the code changed since MUTATION_BASE, failing when fewer
# than MUTATION_THRESHOLD percent of its mutants are caught.
GREMLINS_VERSION   := v0.8.0
GREMLINS           ?= go run github.com/go-gremlins/gremlins/cmd/gremlins@$(GREMLINS_VERSION)
MUTATION_BASE      ?= origin/main
MUTATION_THRESHOLD ?= 70

.PHONY: mutation mutation-go mutation-go-diff mutation-web mutation-web-diff
mutation: mutation-go mutation-web

mutation-go:
	$(GREMLINS) unleash .

mutation-go-diff:
	GREMLINS="$(GREMLINS)" ./hack/mutation-changed-go.sh "$(MUTATION_BASE)" $(MUTATION_THRESHOLD)

mutation-web:
	cd web && npm ci && npm run mutation

mutation-web-diff:
	cd web && npm ci
	MUTATION_BREAK=$(MUTATION_THRESHOLD) hack/mutation-changed-web.sh "$(MUTATION_BASE)"

lint:
	golangci-lint run ./...

generate:
	go generate $(PKG)

fmt:
	gofmt -s -w $$(git ls-files '*.go')

tidy:
	go mod tidy

# Upgrades Go modules and npm packages to their latest minor/patch releases
# and regenerates the third-party license lists. Major versions stay manual.
upgrade:
	go get -u -t $(PKG)
	go mod tidy
	cd web && npm update --save
	go run ./hack/licenses
	go run ./hack/licenses -npm web -out web/THIRD_PARTY_LICENSES.md
	cd desktop && go mod tidy
	go run ./hack/licenses -dir desktop -goos darwin -pkg . -out THIRD_PARTY_LICENSES.md
	go run ./hack/licenses -dir desktop -goos linux -pkg . -out THIRD_PARTY_LICENSES.linux.md

# Tags the tip of origin/main as $(TAG) and pushes it, which starts the
# release workflow (CONTRIBUTING.md#releases). DRY_RUN=1 only checks.
release:
	@test -n "$(TAG)" || { echo "usage: make release TAG=vX.Y.Z  (DRY_RUN=1 to only check)"; git tag --list 'v*' --sort=-v:refname | head -n 1 | sed 's/^/latest tag: /'; exit 2; }
	DRY_RUN=$(DRY_RUN) hack/release.sh $(TAG)

clean:
	rm -rf bin dist coverage.out coverage
	find web/dist -mindepth 1 ! -name README.txt -delete 2>/dev/null || true

# The desktop app (ADR 0027) is its own module under desktop/ and needs cgo:
# Xcode command line tools on macOS, GTK 4 and WebKitGTK 6 headers on Linux
# (libgtk-4-dev libwebkitgtk-6.0-dev). app-macos builds bin/Icaro.app;
# app-linux builds bin/Icaro_<version>_linux_<arch>_desktop.tar.gz.
APP_BIN ?= bin/icaro-app

.PHONY: app app-test app-macos app-linux
app:
	cd desktop && go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o ../$(APP_BIN) .

app-test:
	cd desktop && go vet ./... && go test -race -count=1 ./...

app-macos:
	desktop/build/bundle.sh bin $(VERSION)

app-linux:
	desktop/build/package-linux.sh bin $(VERSION)

DAEMON_IMAGE ?= ghcr.io/ggrocco/icaro:$(VERSION)

# The daemon image (ADR 0062): icaro serve with the web UI, built entirely
# inside Docker (no local Go or Node needed). docs/docker.md runs it.
.PHONY: image-daemon
image-daemon:
	docker build --build-arg VERSION=$(VERSION) -t $(DAEMON_IMAGE) .

AGENT_IMAGE ?= ghcr.io/ggrocco/icaro-agent-base:$(VERSION)
AGENT_ARCH  ?= $(shell go env GOARCH)

# The agent base image embeds a static Linux icaro for internal commands.
.PHONY: image-agent
image-agent:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(AGENT_ARCH) go build -ldflags '$(LDFLAGS)' -o bin/icaro-linux ./cmd/icaro
	docker build -f images/agent-base/Dockerfile -t $(AGENT_IMAGE) .

BROWSER_IMAGE ?= ghcr.io/ggrocco/icaro-agent-browser:$(VERSION)

# The browser image (ADR 0044) builds on the agent base image; run
# image-agent first, or pass AGENT_IMAGE=<a published base image>.
.PHONY: image-browser
image-browser:
	docker build -f images/agent-browser/Dockerfile --build-arg BASE_IMAGE=$(AGENT_IMAGE) -t $(BROWSER_IMAGE) .

COMPUTER_IMAGE ?= ghcr.io/ggrocco/icaro-computer:$(VERSION)

# The computer image (ADR 0053) embeds a static Linux icaro, the supervisor.
.PHONY: image-computer
image-computer:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(AGENT_ARCH) go build -ldflags '$(LDFLAGS)' -o bin/icaro-linux ./cmd/icaro
	docker build -f images/computer/Dockerfile -t $(COMPUTER_IMAGE) .
