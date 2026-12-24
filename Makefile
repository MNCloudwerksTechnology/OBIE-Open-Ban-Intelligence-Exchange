# OBIE build tooling. Run `make help` for an overview; `make ci` must pass
# before every commit.

GO      ?= go
MODULE  := github.com/MNCloudwerksTechnology/obie
CMDS    := obied obiectl
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X $(MODULE)/internal/version.Version=$(VERSION)

BIN_DIR   := $(CURDIR)/bin
TOOLS_DIR := $(BIN_DIR)/tools

# Pinned tool versions. Tools are installed into a versioned directory under
# ./bin/tools, so bumping a version here reinstalls it automatically.
GOLANGCI_LINT_VERSION   := v2.14.0
GOVULNCHECK_VERSION     := v1.8.0
ACTIONLINT_VERSION      := v1.7.12
CYCLONEDX_GOMOD_VERSION := v1.12.0
OSV_SCANNER_VERSION     := v2.6.0
CRANE_VERSION           := v0.22.1
COSIGN_VERSION          := v3.1.7
# markdownlint-cli2 is an npm package; it needs Node.js and npm.
MARKDOWNLINT_VERSION    := 0.23.3

GOLANGCI_LINT   := $(TOOLS_DIR)/golangci-lint-$(GOLANGCI_LINT_VERSION)/golangci-lint
GOVULNCHECK     := $(TOOLS_DIR)/govulncheck-$(GOVULNCHECK_VERSION)/govulncheck
ACTIONLINT      := $(TOOLS_DIR)/actionlint-$(ACTIONLINT_VERSION)/actionlint
CYCLONEDX_GOMOD := $(TOOLS_DIR)/cyclonedx-gomod-$(CYCLONEDX_GOMOD_VERSION)/cyclonedx-gomod
OSV_SCANNER     := $(TOOLS_DIR)/osv-scanner-$(OSV_SCANNER_VERSION)/osv-scanner
CRANE           := $(TOOLS_DIR)/crane-$(CRANE_VERSION)/crane
COSIGN          := $(TOOLS_DIR)/cosign-$(COSIGN_VERSION)/cosign
MARKDOWNLINT    := $(TOOLS_DIR)/markdownlint-cli2-$(MARKDOWNLINT_VERSION)/node_modules/.bin/markdownlint-cli2

# Release artefacts (make release VERSION=x.y.z).
RELEASE_DIR := $(CURDIR)/dist/release

# The Gitea workflows are the source; the GitHub mirrors must be byte-identical.
WORKFLOWS := ci.yml release.yml vulnerability-watch.yml website-release.yml

.DEFAULT_GOAL := build

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*## "}; {printf "  %-10s %s\n", $$1, $$2}'

.PHONY: build
build: ## Build static binaries into ./bin/
	@mkdir -p $(BIN_DIR)
	@for cmd in $(CMDS); do \
		echo "go build $$cmd ($(VERSION))"; \
		CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' \
			-o $(BIN_DIR)/$$cmd ./cmd/$$cmd || exit 1; \
	done

.PHONY: test
test: ## Run all tests with the race detector
	$(GO) test -race -count=1 ./...

# What promises a time is measured without the race detector, which alone
# multiplies it, and not beside the other tests.
.PHONY: test-timing
test-timing: ## Run the tests that promise a time, without the race detector
	$(GO) test -count=1 -run '^TestReloadOfALargeRoster$$' ./internal/daemon

# PRIVILEGED_PKGS are the packages with tests behind the `privileged` build
# tag. `make test` runs the others; running them again beside the firewall
# tests only loads the machine.
PRIVILEGED_PKGS = $(sort $(dir $(shell grep -rl --include='*_test.go' --exclude-dir=node_modules '^//go:build privileged' ./cmd ./internal ./packaging ./pkg ./test ./contrib)))

.PHONY: test-privileged
test-privileged: ## Run the tests of the packages with the `privileged` build tag (needs user namespaces or root)
	@test -n '$(PRIVILEGED_PKGS)' || { echo "no package has privileged tests" >&2; exit 1; }
	$(GO) test -race -count=1 -tags privileged $(PRIVILEGED_PKGS)

# USERNS is the switch with which AppArmor keeps ordinary users from using
# user namespaces, on by default in Ubuntu since 24.04.
USERNS := kernel.apparmor_restrict_unprivileged_userns

.PHONY: allow-namespaces
allow-namespaces: ## Allow user namespaces, which the full-disk and firewall tests need, until the next boot (Ubuntu, sudo)
	@case "$$(sysctl -n $(USERNS) 2>/dev/null)" in \
	''|0) echo "AppArmor does not restrict user namespaces here" ;; \
	*) if [ "$$(id -u)" -eq 0 ]; then sysctl -w $(USERNS)=0; else sudo sysctl -w $(USERNS)=0; fi ;; \
	esac

.PHONY: vet
vet: ## Run go vet
	$(GO) vet ./...

.PHONY: fmt-check
fmt-check: ## Fail if any Go file is not gofmt-formatted
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt needed for:"; echo "$$unformatted"; exit 1; \
	fi

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Run golangci-lint (pinned version, .golangci.yml)
	$(GOLANGCI_LINT) run ./...

.PHONY: vuln
vuln: $(GOVULNCHECK) ## Scan for known vulnerabilities with govulncheck
	$(GOVULNCHECK) ./...

# VULNWATCH_FLAGS are more flags for the scan, such as -issues.
VULNWATCH_FLAGS ?=

.PHONY: vuln-watch
vuln-watch: $(GOVULNCHECK) $(OSV_SCANNER) $(CRANE) ## Scan the published releases and images of every supported version for known vulnerabilities (ADR 0053)
	$(GO) run ./packaging/vulnwatch scan -govulncheck $(GOVULNCHECK) -osv-scanner $(OSV_SCANNER) -crane $(CRANE) $(VULNWATCH_FLAGS)

.PHONY: vuln-watch-status
vuln-watch-status: ## Fail if the scheduled scan of the releases on GitHub stopped running
	$(GO) run ./packaging/vulnwatch schedule

.PHONY: vuln-watch-check
vuln-watch-check: $(GOVULNCHECK) $(OSV_SCANNER) $(CRANE) ## Check that the scan reports a release with a known vulnerable module (network)
	GOVULNCHECK=$(GOVULNCHECK) OSV_SCANNER=$(OSV_SCANNER) CRANE=$(CRANE) \
		$(GO) test -tags vulnwatch -run '^TestScanReportsKnownVulnerableModule$$' -count=1 -v -timeout 10m ./packaging/vulnwatch

.PHONY: lint-workflows
lint-workflows: $(ACTIONLINT) ## Validate the CI workflows with actionlint and check they are identical
	$(ACTIONLINT) $(foreach w,$(WORKFLOWS),.gitea/workflows/$(w) .github/workflows/$(w))
	@for w in $(WORKFLOWS); do \
		cmp -s .gitea/workflows/$$w .github/workflows/$$w || { \
			echo ".gitea/workflows/$$w and .github/workflows/$$w differ; keep them identical"; \
			exit 1; \
		}; \
	done

.PHONY: lint-md
lint-md: $(MARKDOWNLINT) ## Lint the Markdown files with markdownlint-cli2 (.markdownlint-cli2.yaml)
	$(MARKDOWNLINT) '**/*.md'

.PHONY: release
release: $(CYCLONEDX_GOMOD) ## Build reproducible release tarballs, SBOMs and SHA256SUMS (VERSION=x.y.z)
	VERSION='$(VERSION)' GO='$(GO)' CYCLONEDX_GOMOD='$(CYCLONEDX_GOMOD)' packaging/release.sh $(RELEASE_DIR)

# The maintainer's part of a signed release (ADR 0052); the step in between,
# packaging/sign-release.sh sign, runs where the key is.
.PHONY: sign-prepare
sign-prepare: $(CYCLONEDX_GOMOD) $(CRANE) $(COSIGN) ## Check the draft release VERSION against this checkout and write what is to be signed (never in CI)
	@CRANE=$(CRANE) COSIGN=$(COSIGN) TOKEN="$${TOKEN:-$$(gh auth token)}" packaging/sign-release.sh prepare '$(VERSION)'

.PHONY: interop-check
interop-check: ## Check over the network that obied, and with TARGET another implementation, speaks obie/0.1 (test/interop)
	@$(GO) run ./test/interop -target test/interop/obied.sh $(if $(TARGET),-target '$(TARGET)')

.PHONY: interop-release
interop-release: ## Before a release: the same with a named version of another implementation, from INTEROP_NAME and INTEROP_TARGET or INTEROP_NODE; fails without
	@GO=$(GO) packaging/interop-release.sh

.PHONY: sign-attach
sign-attach: $(CRANE) $(COSIGN) ## Attach the signatures to the release VERSION and its image, and publish it (never in CI)
	@CRANE=$(CRANE) COSIGN=$(COSIGN) TOKEN="$${TOKEN:-$$(gh auth token)}" packaging/sign-release.sh attach '$(VERSION)'

.PHONY: signing-check
signing-check: $(CYCLONEDX_GOMOD) $(CRANE) $(COSIGN) ## Take a release through signing with a throw-away key: tampered files and unsigned images must fail (docker)
	CRANE=$(CRANE) COSIGN=$(COSIGN) \
		$(GO) test -tags signing -run '^TestSignedRelease$$' -count=1 -v -timeout 25m ./packaging

.PHONY: image
image: ## Build the container image obie:$(VERSION) (docker)
	docker build --build-arg VERSION='$(VERSION)' -t obie:$(VERSION) .

.PHONY: lab-smoke
lab-smoke: ## Start the 3-node compose lab, check the nodes see each other and block, remove it (docker)
	packaging/compose/smoke-test.sh

.PHONY: sandbox-check
sandbox-check: ## Run every step of documentation/sandbox.md against a sandbox of its own and compare the output (docker)
	$(GO) test -tags sandbox -run '^TestWalkthrough$$' -count=1 -v -timeout 20m ./test/sandbox

.PHONY: tutorial-check
tutorial-check: $(CYCLONEDX_GOMOD) ## Run every command of documentation/getting-started.md on a systemd host in a container and compare the output; switch enforcement on again on a server with little memory; then check the service with systemd (docker, privileged)
	$(GO) test -tags tutorial -run '^(TestTutorial|TestSmallServer|TestService)$$' -count=1 -v -timeout 30m ./test/tutorial -tutorial.cyclonedx=$(CYCLONEDX_GOMOD)

.PHONY: guides-check
guides-check: $(CYCLONEDX_GOMOD) ## Run every command of the how-to guides in documentation/guides on a systemd host in a container and compare the output (docker, privileged)
	$(GO) test -tags tutorial -run '^TestGuides$$' -count=1 -v -timeout 60m ./test/tutorial -tutorial.cyclonedx=$(CYCLONEDX_GOMOD)

.PHONY: docker-check
docker-check: ## Block an attacker in front of real Docker containers: host and published ports, IPv4 and IPv6, across restarts (docker, privileged)
	$(GO) test -tags docker -run '^TestPublishedPorts$$' -count=1 -v -timeout 10m ./test/docker

.PHONY: fail2ban-versions
fail2ban-versions: ## Ban and unban through the Fail2Ban action with the Fail2Ban of current distributions (docker); not part of `make ci`
	contrib/fail2ban/check-versions.sh

.PHONY: check-unit
check-unit: build ## Check the systemd unit with systemd-analyze (verify, exposure <= 3.0)
	packaging/systemd/check-unit.sh $(BIN_DIR)

# FUZZTIME is how long `make fuzz` runs each fuzz target.
FUZZTIME ?= 30s

.PHONY: fuzz
fuzz: ## Run every fuzz target (func Fuzz* in *_test.go) for FUZZTIME each (default 30s)
	@set -e; \
	for file in $$(grep -rl --include='*_test.go' --exclude-dir=website '^func Fuzz' . | sort); do \
		for target in $$(sed -n 's/^func \(Fuzz[A-Za-z0-9_]*\)(.*/\1/p' "$$file"); do \
			echo "fuzz $$target in $$(dirname "$$file") for $(FUZZTIME)"; \
			$(GO) test -run='^$$' -fuzz="^$$target\$$" -fuzztime=$(FUZZTIME) "$$(dirname "$$file")"; \
		done; \
	done

# SOAKTIME is how long `make soak` sends events; SOAKRATE how many per second.
SOAKTIME ?= 30m
SOAKRATE ?= 50

.PHONY: soak
soak: ## Run the soak test (3 nodes, SOAKRATE events/s for SOAKTIME, default 50/s for 30m); not part of `make ci`
	$(GO) test -tags soak -run '^TestSoak$$' -count=1 -v -timeout 0 ./test/e2e \
		-soak.duration=$(SOAKTIME) -soak.rate=$(SOAKRATE)

# SCENARIO is what `make sim-routing` runs: a scenario (e.g. A-eclipse), a
# group (A, B, C, T, reduced) or all; SEEDS the seeds of each router
# variant; SIMPARALLEL the runs at once (an A-eclipse run needs about 40 GB);
# SIMOUT the directory of the reports; SIMCACHE the directory that keeps each
# finished run, so that an interrupted run resumes (empty it after changing
# the code); SIMBUDGET how long runs are started for (0 is no limit). They
# are set for this target only, as the trust simulation's are for its own.
sim-routing: SCENARIO    ?= reduced
sim-routing: SEEDS       ?= 20
sim-routing: SIMPARALLEL ?= 2
sim-routing: SIMOUT      ?= $(CURDIR)/dist/sim-routing
sim-routing: SIMCACHE    ?= $(SIMOUT)/cache
sim-routing: SIMBUDGET   ?= 0

.PHONY: sim-routing
sim-routing: ## Run the routing simulation SCENARIO with SEEDS seeds and write its reports to SIMOUT (ADR 0035); only `reduced` runs in CI
	$(GO) test -tags sim -run '^TestRouting$$' -count=1 -v -timeout 0 -parallel $(SIMPARALLEL) ./test/sim \
		-sim.scenario=$(SCENARIO) -sim.seeds=$(SEEDS) -sim.out=$(SIMOUT) -sim.cache=$(SIMCACHE) \
		-sim.version=$(VERSION) -sim.budget=$(SIMBUDGET)

# RESOURCESVERDICTS are the verdicts the measured node holds at each
# measurement of `make resources`; RESOURCESRATE how many reports per second
# each of the two publishing nodes sends.
RESOURCESVERDICTS ?= 10000,100000
RESOURCESRATE     ?= 100

.PHONY: resources
resources: build ## Measure one node's memory, CPU and disk in a 3-node mesh: idle, receiving verdicts, at rest; not part of `make ci`
	$(GO) test -tags resources -run '^TestResources$$' -count=1 -v -timeout 0 ./test/resources \
		-resources.bin=$(BIN_DIR) -resources.verdicts=$(RESOURCESVERDICTS) -resources.rate=$(RESOURCESRATE)

# CLIENTS are the servers `make capacity` connects to the hubs, CAPACITYTIME
# how long it measures them, CAPACITYLOST for how long it then kills a hub,
# CAPACITYFLAGS further flags of the test (test/capacity).
CLIENTS       ?= 1000
CAPACITYTIME  ?= 5m
CAPACITYLOST  ?= 2m
CAPACITYFLAGS ?= -capacity.burst=100

.PHONY: capacity
capacity: build ## Measure two hubs with CLIENTS connected servers: delivery, memory, CPU, files and traffic, also while a hub is lost; not part of `make ci`
	$(GO) test -tags capacity -run '^TestCapacity$$' -count=1 -v -timeout 0 ./test/capacity \
		-capacity.bin=$(BIN_DIR) -capacity.clients=$(CLIENTS) -capacity.for=$(CAPACITYTIME) -capacity.lost=$(CAPACITYLOST) $(CAPACITYFLAGS)

# The trust simulation (ADR 0034): SCENARIO is baseline, reduced (the one CI
# runs) or one behavior model; SEEDS the number of seeds; TRACE a trace file
# to replay instead of the synthetic world; OUT the report's directory.
# Finished runs are kept in SIMCACHE, so an interrupted scenario resumes.
sim-trust: SCENARIO ?= reduced
sim-trust: SEEDS ?= 20
sim-trust: TRACE ?=
sim-trust: OUT ?= $(BIN_DIR)/sim-trust/$(SCENARIO)
sim-trust: SIMCACHE ?= $(BIN_DIR)/sim-trust/cache

.PHONY: sim-trust
sim-trust: ## Run the trust simulation SCENARIO (default reduced) over SEEDS seeds, report to OUT; not part of `make ci`
	$(GO) test -tags simtrust -run '^TestSimTrust$$' -count=1 -v -timeout 0 ./test/simtrust \
		-simtrust.scenario='$(SCENARIO)' -simtrust.seeds='$(SEEDS)' -simtrust.trace='$(abspath $(TRACE))' \
		-simtrust.out='$(abspath $(OUT))' -simtrust.cache='$(abspath $(SIMCACHE))' -simtrust.version='$(VERSION)'

.PHONY: ci
ci: fmt-check vet lint lint-workflows lint-md test test-timing vuln ## Run every check the CI gate runs

.PHONY: clean
clean: ## Remove build output, release artefacts and installed tools
	rm -rf $(BIN_DIR) $(RELEASE_DIR)

$(GOLANGCI_LINT):
	GOBIN=$(dir $@) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GOVULNCHECK):
	GOBIN=$(dir $@) $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

$(ACTIONLINT):
	GOBIN=$(dir $@) $(GO) install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

$(MARKDOWNLINT):
	npm install --prefix $(TOOLS_DIR)/markdownlint-cli2-$(MARKDOWNLINT_VERSION) --no-audit --no-fund \
		markdownlint-cli2@$(MARKDOWNLINT_VERSION)

$(OSV_SCANNER):
	GOBIN=$(dir $@) $(GO) install github.com/google/osv-scanner/v2/cmd/osv-scanner@$(OSV_SCANNER_VERSION)

$(CRANE):
	GOBIN=$(dir $@) $(GO) install github.com/google/go-containerregistry/cmd/crane@$(CRANE_VERSION)

$(COSIGN):
	GOBIN=$(dir $@) $(GO) install github.com/sigstore/cosign/v3/cmd/cosign@$(COSIGN_VERSION)

$(CYCLONEDX_GOMOD):
	GOBIN=$(dir $@) $(GO) install github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod@$(CYCLONEDX_GOMOD_VERSION)
