# Load .env if it exists
-include .env
export

.PHONY: all setup vendor patch-vendor patch-check sqlc-check swagger swagger-check vulncheck desktop-audit build build-all build-linux vet test test-race test-race-no-e2e test-darwin test-darwin-keys root-flags test-flags preflight netlab ci-passed \
       generate clean clean-vendor clean-stuck-dumps frontend frontend-embed \
       run dev release wifi-snapshot \
       desktop-build desktop-app desktop-dev desktop-smoke desktop-clean

# Version injection via ldflags.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS  = -s -w -X github.com/trustos/hopssh/internal/buildinfo.Version=$(VERSION) -X github.com/trustos/hopssh/internal/buildinfo.Commit=$(COMMIT) -X github.com/trustos/hopssh/internal/buildinfo.ClientType=cli
# Desktop builds (the .app's bundled sidecar) must report ClientType=desktop
# so the dashboard renders "🖥 Desktop" for nodes running this binary.
DESKTOP_LDFLAGS = -s -w -X github.com/trustos/hopssh/internal/buildinfo.Version=$(VERSION) -X github.com/trustos/hopssh/internal/buildinfo.Commit=$(COMMIT) -X github.com/trustos/hopssh/internal/buildinfo.ClientType=desktop

# Default: build Go binaries only (assumes frontend already built or not needed).
all: build

# First-time setup: vendor dependencies and apply patches.
setup: vendor
	@echo ""
	@echo "==> Setup complete. Run 'make build' to compile."

# Vendor dependencies and apply patches.
vendor:
	go mod tidy
	go mod vendor
	$(MAKE) patch-vendor

# Apply patches to vendored dependencies.
patch-vendor:
	@echo "==> Applying vendor patches..."
	@for p in patches/*.patch; do \
		if (cd vendor && patch -p1 --forward --dry-run --silent < "../$$p" >/dev/null 2>&1); then \
			(cd vendor && patch -p1 --forward --silent < "../$$p") && echo "    applied: $$p" || exit 1; \
		elif (cd vendor && patch -p1 -R --dry-run --silent < "../$$p" >/dev/null 2>&1); then \
			echo "    already applied: $$p"; \
		else \
			echo "==> FAILED: $$p does not apply to vendor/. Nothing of it was written; the patches before it are in."; \
			exit 1; \
		fi; \
	done
	@# patch keeps a .orig when a hunk lands at an offset, which the second
	@# of two patches of one file can do; patch-check takes it for a hand edit.
	@find vendor/github.com/slackhq/nebula vendor/gvisor.dev/gvisor -name '*.orig' -delete
	@echo "==> Done."

# Check the patches against a pristine vendor tree: each applies alone, in
# either order they give the same files, and vendor/ is what they make.
patch-check:
	@scripts/patch-check.sh

# Build Go binaries.
build:
	@test -d vendor || (echo "Run 'make setup' first." && exit 1)
	go build -mod=vendor -ldflags='$(LDFLAGS)' -o hop-agent ./cmd/agent
	go build -mod=vendor -ldflags='$(LDFLAGS)' -o hop-server ./cmd/server

# Build frontend (SvelteKit SPA).
frontend:
	cd frontend && npm ci && npm run build

# Copy frontend build into Go embed location.
frontend-embed: frontend
	rm -rf internal/frontend/dist
	mkdir -p internal/frontend/dist
	cp -r frontend/build/* internal/frontend/dist/

# Build everything: frontend + Go binaries.
build-all: frontend-embed build

# Build for a specific Linux platform.
build-linux:
	@test -d vendor || (echo "Run 'make setup' first." && exit 1)
	GOOS=linux GOARCH=$(or $(GOARCH),amd64) go build -mod=vendor -trimpath -ldflags='$(LDFLAGS)' -o hop-agent-linux-$(or $(GOARCH),amd64) ./cmd/agent
	GOOS=linux GOARCH=$(or $(GOARCH),amd64) go build -mod=vendor -trimpath -ldflags='$(LDFLAGS)' -o hop-server-linux-$(or $(GOARCH),amd64) ./cmd/server

# Deploy agent to both local Macs (build + copy + restart).
dev-deploy:
	@./scripts/dev-deploy.sh

# Deploy the macOS Tauri .app to both local Macs (build agent + bundle
# .app + tar + scp + install + open). Mirror of dev-deploy but for the
# desktop client. Useful for fast iteration on UI/UX changes — much
# faster than make release + waiting for CI to build a DMG.
#
# Override env: LAPTOP_HOST, LAPTOP_USER, SKIP_LAPTOP=1, SKIP_LOCAL=1.
dev-deploy-desktop:
	@./scripts/dev-deploy-desktop.sh

# Deploy control plane to remote server (cross-compile + scp + restart).
# Requires DEPLOY_HOST, DEPLOY_USER, DEPLOY_KEY in .env
dev-deploy-server:
	@./scripts/dev-deploy-server.sh

# Run go vet, for every system we ship for: test files that Windows cannot
# compile stopped vet there, and nothing showed it (found 2026-11-28).
vet:
	@for os in darwin linux windows; do echo "vet ($$os)"; GOOS=$$os go vet -mod=vendor ./... || exit 1; done

# Regenerate sqlc code from .sql query files (downloads sqlc the first time).
SQLC = github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0
generate:
	go run $(SQLC) generate

# The generated code matches the migrations and the queries. Migrations 008 to
# 013 went in without it (found 2026-11-28). SQLC_BIN: a sqlc binary to use
# instead of building the one above (CI downloads the release, checksum checked).
SQLC_RUN = $(if $(SQLC_BIN),$(SQLC_BIN),go run $(SQLC))
sqlc-check:
	$(SQLC_RUN) diff

# Regenerate the API docs in swagger/ (served at /swagger/) from the handlers'
# annotations (downloads swag the first time; the version go.mod has).
SWAG = github.com/swaggo/swag/v2/cmd/swag@v2.0.0-rc5
swagger:
	go run $(SWAG) init -q -g cmd/server/main.go --parseDependency -o swagger

# The API docs match the annotations: regenerate and compare with the last
# commit (docs only staged do not count). They were made last in April, with
# none of the firewall routes (found 2026-11-28).
swagger-check: swagger
	@git diff --exit-code --stat HEAD -- swagger || { echo "swagger/ did not match the annotations; make swagger rewrote it, commit the result"; exit 1; }

# Known vulnerabilities in the code we call: the vendored modules and the
# standard library of this Go (asks vuln.go.dev). A new advisory stops CI and
# a release until the dependency or Go is updated. For every system we ship
# for: govulncheck sees the files of one GOOS, and Windows and macOS have code
# of their own (the service, wintun, macOS's cert verifier). Installed, not
# `go run`, as GOOS=windows go run would build it for Windows.
GOVULNCHECK = golang.org/x/vuln/cmd/govulncheck@v1.10.0
vulncheck:
	@bin=$$(mktemp -d) && trap 'rm -rf "$$bin"' EXIT && GOBIN=$$bin go install $(GOVULNCHECK) && \
	for os in darwin linux windows; do echo "vulncheck ($$os)"; GOOS=$$os "$$bin/govulncheck" ./... || exit 1; done

# Known vulnerabilities in the desktop app's Rust crates (RustSec; installs
# cargo-audit the first time). It audits the committed Cargo.lock, the one the
# desktop builds use (--locked), so CI and a release check the crates their
# installers link. Nothing generates a lock here: without the committed file
# the audit fails.
CARGO_AUDIT_VERSION = 0.23.0
desktop-audit:
	@command -v cargo-audit >/dev/null 2>&1 || cargo install cargo-audit --locked --version $(CARGO_AUDIT_VERSION)
	@test -f clients/desktop/src-tauri/Cargo.lock || { echo "clients/desktop/src-tauri/Cargo.lock is not committed: nothing to audit"; exit 1; }
	cargo audit --file clients/desktop/src-tauri/Cargo.lock

# A suite in three parts, for CI to run each on its own machine: the tests
# named in the first list, those named in the second (and not the first), and
# the rest. A test in neither list is in the third, so none is left out; a
# list only decides how long each part takes. PART=1, 2 or 3; without PART,
# the whole suite. $(1) and $(2) are the lists, $(3) the flags' prefix: - for
# go test, -test. for a test binary.
part-flags = $(if $(PART),$(or $(call part-$(PART),$(1),$(2),$(3)),$(error PART is 1, 2 or 3, not $(PART))))
part-1 = $(3)run '^($(1))$$'
part-2 = $(3)run '^($(2))$$' $(3)skip '^($(1))$$'
part-3 = $(3)skip '^($(1)|$(2))$$'

# The Linux suite in seven shards, for seven machines (CI's test job). Each
# line of scripts/linux-shards.txt is a shard number and a test name; every
# test that builds for Linux is on exactly one line (internal/cigate checks
# it). SHARD=1 to 7; the flags name the shard's tests. Seven, not eight: the
# slowest shard is the one with TestE2E_Blocklist alone (about 150 s on the
# measurement VM: arm64 Linux, a podman container, -p 1; no split can shorten
# it), and an eighth shard does not shorten it, while the PR's jobs at once must
# fit in 20.
SHARDS = 1 2 3 4 5 6 7
shard-tests = $(shell awk '$$1 == $(1) { print $$2 }' scripts/linux-shards.txt | paste -sd'|' -)
shard-flags = $(if $(filter $(1),$(SHARDS)),-run '^($(call shard-tests,$(1)))$$',$(error SHARD is one of $(SHARDS), not $(1)))

# The Go tests take about 13 minutes on one machine, most of it waiting: the
# end-to-end tests run one real hop-server at a time per machine (its
# lighthouse ports are fixed), and internal/client's run one after another.
# The lists hold the long ones (measured 2026-12-02): a part waits about 4 to
# 4.5 minutes for the server and spends about 3 in internal/client.
TEST_PART1 = TestE2E_BlockIncoming|TestE2E_OffForHalfAYear|TestE2E_Blocklist
TEST_PART2 = TestE2E_FirewallApplied|TestE2E_Lifecycle|TestE2E_ServerCannotReadItsDatabase|TestE2E_RenewalFailsPastExpiry|TestE2E_FirewallDelivery|TestE2E_BlockIncoming_AfterBusyReload|TestE2E_NewTunnelStays|TestE2E_LighthouseAnswers
TEST_FLAGS = $(if $(SHARD),$(call shard-flags,$(SHARD)),$(call part-flags,$(TEST_PART1),$(TEST_PART2),-))

# The flags of part $(PART) or shard $(SHARD), for the go test commands CI
# writes out itself.
test-flags:
	@echo $(TEST_FLAGS)

# Run tests.
test:
	go test -mod=vendor -timeout 30m $(TEST_FLAGS) ./...

# The packages with goroutines and locks of their own, under the race detector.
# The vendored ones are not part of ./... ; each holds a test that a patch adds
# (internal/cigate checks that every such package is here). On a Mac this is
# the only place the macOS UDP and TUN code is tested.
RACE_PKGS = github.com/slackhq/nebula github.com/slackhq/nebula/udp github.com/slackhq/nebula/cert ./internal/client ./internal/mesh ./internal/scdns
test-race:
	go test -mod=vendor -race -timeout 30m $(TEST_FLAGS) $(RACE_PKGS)

# The race detector without the end-to-end tests, which run with -race on main
# and nightly (test-race PART=N there). A pull request runs this.
test-race-no-e2e:
	go test -mod=vendor -race -timeout 30m -skip '^TestE2E_' $(RACE_PKGS)

# The tests a Mac runs on a pull request (ci.yml, darwin): the ones only a Mac
# runs (a GOOS check, a *_darwin_test.go file), the macOS install script's
# tests, and one end-to-end over the Mac's UDP. PKGS names the packages to run;
# without it, all of them (CI runs them in one job). The release-keys tests
# are in MAC_KEYS_TESTS, in a job of their own. The full Mac suite (make test and
# test-race) runs by hand on macos.yml and each night on nightly.yml.
MAC_PR_TESTS = TestDarwinRoutingTable_System|TestDetectParallelInstall_LegacyConfigDirDetected|TestDetectParallelInstall_NoSignals|TestDetectParallelInstall_NotDarwin|TestDetectParallelInstall_SystemAgentSelfSuppress|TestUninstallTargetsCoverDarwin|TestUninstallTargetsExcludeDesktopAppBundle|TestAdHocSignsABinary|TestApply_ResignsTheInstalledBinaryOnDarwin|TestMacInstallScript_MountsOnlyWhatItCouldCheck|TestMacInstallScript_RefusesAnEmptyChecksum|TestMacInstallScript_NeverTakesTheServiceBack|TestMacInstallScript_LeavesNoSudoLoopBehind|TestE2E_LighthouseAnswers|TestExitDNSBindsBesideAWildcardListener|TestPasteboard_RoundTripKeepsTheUsersClipboard|TestReadPasteboard_CutsALongTextAtTheLimit|TestReadPasteboard_NoTextIsEmptyNotAnError|TestReadPasteboard_AFailingPbpasteIsAnError|TestPasteboard_SyncAnnouncesACopyAndWritesARemoteClip|TestClipboardBoard_IsThePasteboardOnDarwin|TestReadPasteboard_RichTextWithNoPlainTextIsNoText|TestReadPasteboard_TextThatMentionsRTFLaterIsText|TestWritePasteboard_RefusesRichHeaders|TestWritePasteboard_PlainTextGoesToPbcopy|TestPbpaste_ExitsZeroWhenThePasteboardHasNoText|TestSyncExitHostRoutes_System|TestExitInterfaceChanged_RebindsEverySocket|TestExitUseUpHostRoutesBeforeQuarters_System|TestExitHostRoutesRefreshDuringTeardown|TestExitHostRoutesLoopFollowsTheNetwork|TestDynamicStore_System|TestEntryValue|TestExitDNSUp_Entry|TestExitDNSUp_UnreadableService|TestExitUseDown_EntryFirst|TestExitDNS_ServersSetMeanwhile|TestExitForeignDNS|TestExitCheckDNS_AnsweredByAnother|TestExitLoopKeepsTheEntry|TestLogRotation_RealNewsyslog|TestKeepLogRotated_AnotherOutput|TestKeepLogRotated_RemovedLog|TestDupOnto_WritesDuringTheSwap
test-darwin:
	go test -mod=vendor -count=1 -timeout 30m -run '^($(MAC_PR_TESTS))$$' $(or $(PKGS),./internal/client ./internal/api ./internal/selfupdate ./internal/scdns)

# The release-keys tests on a Mac (ci.yml, darwin-keys): /bin/bash there is version
# 3.2, the owner's, and the script runs under it, with the real minisign. Linux runs
# them too (shard 5 of the Linux suite, under bash 5). They have a job of their own:
# they were most of the darwin job's time (467 s on a GitHub runner, 2026-12-14).
MAC_KEYS_TESTS = TestReleaseKeys_Success|TestReleaseKeys_VaultStates|TestReleaseKeys_Tools|TestReleaseKeys_Failures|TestReleaseKeys_Replace|TestReleaseKeys_Idempotence|TestReleaseKeys_ServerAddress|TestReleaseKeys_APIKey|TestReleaseKeys_APIKeyAskedAgain|TestReleaseKeys_APIKeyRefused|TestReleaseKeys_LoginChecks|TestReleaseKeys_Interrupt|TestReleaseKeys_LogoutFailure|TestReleaseKeys_SecretNotEchoed
test-darwin-keys:
	go test -mod=vendor -count=1 -timeout 30m -run '^($(MAC_KEYS_TESTS))$$' ./internal/api

# The named tests of a pull request's root job, run as root: the lifecycle
# test in kernel mode, and the tests that failed only as root (docs/wiki/log.md:
# the five path tests, and the harness's pin, which keeps the userspace mode
# the peers need). The kernel-TUN device test has its own step in ci.yml.
ROOT_TESTS = TestE2E_Lifecycle|TestE2E_RootStaysInUserspace|TestCurrentTunMode_AutoUpgradeReflectedWhenPrivileged|TestE2E_NewTunnelStays|TestE2E_StartsWhereBothHear|TestE2E_MeetOnTheLAN|TestE2E_QuestionMovesNobody|TestE2E_NoAnswerToADeniedAddress
root-flags:
	@echo -run '^($(ROOT_TESTS))$$'

# What CI checks, run on this machine with its Go. make release does not run
# it (since 2026-12-03): CI ran the same on main, with the Go of the releases.
preflight: patch-check vet sqlc-check swagger-check vulncheck test test-race

# Run the network lab: the real server and agents behind simulated routers.
# Needs root on Linux, or the podman VM on a Mac. ARGS go to the test binary.
# PART=1, 2 or 3 runs a part of it (see part-flags), as CI does: about 20
# minutes on one machine, most of it in a few long scenarios. CI runs parts 2
# and 3 on a pull request, each with -test.parallel 20: at most 20 parallel
# units run at once (a test or subtest that calls t.Parallel; a parent with
# parallel subtests holds no unit while they run). A top-level test that is not
# parallel runs alone before the parallel ones, with its parallel subtests.
# TestLimitedLine is one (about 73 s), and it measures throughput, which fails
# when the host is loaded (open-questions, 2026-11-26), so it is in part 1 (push
# and nightly), not beside 20 labs. Part 3's floor is then the build (about
# 45 s) and TestExitNode (about 207 s); part 2's is TestSubnetRoute (about
# 198 s). The part guard counts top-level tests only
# (TestNetlabPartsFitTheParallelLimit).
NETLAB_PART1 = TestOneWayLAN|TestIdle|TestOneWayDirect|TestLimitedLine
NETLAB_PART2 = TestSameProvider|TestRoaming|TestTwoPhones|TestBadLine|TestPortMappingStrict|TestRenewalOnTheRelay|TestHairpin|TestOneDirectionBreaks|TestSubnetRoute|TestSlowLines|TestHomeAndPhone|TestPortMovesToTheOther|TestRelayAfterMove
netlab:
	scripts/netlab.sh $(if $(PART),-test.v $(call part-flags,$(NETLAB_PART1),$(NETLAB_PART2),-test.)) $(ARGS)

# Build everything and run the server (frontend embedded in binary).
run: build-all
	./hop-server

# Development mode: run Go backend + SvelteKit dev server with hot reload.
dev:
	@./scripts/dev.sh

SSH_CMD = ssh -o StrictHostKeyChecking=no -i $(DEPLOY_KEY) $(or $(DEPLOY_USER),ubuntu)@$(DEPLOY_HOST)

# SSH into the remote control plane server.
ssh:
	@test -n "$(DEPLOY_HOST)" || (echo "Set DEPLOY_HOST in .env" && exit 1)
	$(SSH_CMD)

# Deploy hopssh to a remote server.
deploy:
	@test -n "$(DEPLOY_HOST)" || (echo "Set DEPLOY_HOST in .env" && exit 1)
	cat deploy/install.sh | $(SSH_CMD) 'sudo bash -s'

# Run a command on the remote server.
remote-exec:
	@test -n "$(DEPLOY_HOST)" || (echo "Set DEPLOY_HOST in .env" && exit 1)
	$(SSH_CMD) '$(CMD)'

# CI's push run passed on this commit of main, and the nightly is green within
# 24 hours (scripts/ci-passed.sh). The release workflows check it too: they no
# longer run the tests again.
ci-passed:
	@scripts/ci-passed.sh "$$(git rev-parse HEAD)"

# Create a new release. It tags the commit of origin/main that CI passed, not
# the commit checked out here: a checkout that is ahead of or behind origin/main,
# or has uncommitted changes, does not change what is released. It reads the
# release keys from that commit too, and stops before tagging when it has none.
# scripts/release checks each step. Running make release again after a stop
# picks up where it stopped.
BUMP ?= patch
DEPLOY ?= yes
release:
	go run -mod=vendor ./scripts/release -bump=$(BUMP) -deploy=$(DEPLOY)

# Remove build artifacts.
clean:
	rm -f hop-agent hop-server
	rm -f hop-agent-linux-* hop-server-linux-*

# Remove vendor directory (re-run `make setup` to restore).
clean-vendor:
	rm -rf vendor/

# Remove accumulated stuck-state-*.txt forensic dumps from this Mac's
# hop-agent config dirs. The agent prunes older-than-7-days dumps on
# every connect, but this is the manual hammer for legacy backlogs
# (pre-v0.10.85 deploys could accumulate hundreds of files when the
# watchdog false-tripped on lighthouse-as-peer). Inspects both bundled
# and system-mode config dirs.
clean-stuck-dumps:
	@echo "Bundled-mode dumps (~/Library/Application Support/hopssh/):"
	@find "$$HOME/Library/Application Support/hopssh" -maxdepth 3 -name 'stuck-state-*.txt' 2>/dev/null | wc -l
	@find "$$HOME/Library/Application Support/hopssh" -maxdepth 3 -name 'stuck-state-*.txt' -delete 2>/dev/null || true
	@echo "System-mode dumps (/etc/hop-agent/):"
	@sudo find /etc/hop-agent -maxdepth 3 -name 'stuck-state-*.txt' 2>/dev/null | wc -l
	@sudo find /etc/hop-agent -maxdepth 3 -name 'stuck-state-*.txt' -delete 2>/dev/null || true
	@echo "Done. Live dumps written by the running agent will reappear if a watchdog trip is in progress."

# Capture a path-state snapshot into the running wifi_comparison.sh
# results dir. Use during a perceived "buggy" window so the spike can
# be correlated against pings.tsv afterwards.
wifi-snapshot:
	@LATEST=$$(ls -td results/wifi-comparison-* 2>/dev/null | head -1); \
	if [ -z "$$LATEST" ]; then \
	    echo "no results/wifi-comparison-* dir found — start with scripts/wifi_comparison.sh first"; \
	    exit 1; \
	fi; \
	STAMP=$$(date +%H%M%S); \
	SNAP="$$LATEST/snapshot-$$STAMP.txt"; \
	{ \
	    echo "=== ts=$$(date +%s) wall=$$(date) ==="; \
	    echo "## last 60s ping summary per VPN"; \
	    awk -F'\t' -v cutoff=$$(($$(date +%s)-60)) 'NR>1 && $$1>cutoff {c[$$2]++; if($$3!="LOSS"){s[$$2]++; n[$$2]+=$$3; if($$3>m[$$2])m[$$2]=$$3}} END{for(k in c) printf "  %-12s n=%d ok=%d max=%.1fms mean=%.1fms\n", k, c[k], s[k], m[k], s[k]?n[k]/s[k]:0}' "$$LATEST/pings.tsv"; \
	    echo; echo "## tailscale status"; tailscale status 2>&1 | head -5; \
	    echo; echo "## ZeroTier MBP peer"; sudo zerotier-cli peers 2>&1 | grep "5a0c0c6ebd" || echo "no MBP peer"; \
	    echo; echo "## WiFi (wdutil)"; sudo wdutil info 2>&1 | sed -n '/^WIFI/,/^[A-Z][A-Z]/p' | head -40; \
	} > "$$SNAP" 2>&1; \
	echo "snapshot saved to: $$SNAP"

# --- Desktop client (Tauri 2 + Svelte) -------------------------------------

DESKTOP_DIR     := clients/desktop
DESKTOP_AGENT   := $(DESKTOP_DIR)/src-tauri/binaries/hop-agent
DESKTOP_APP_OUT := $(DESKTOP_DIR)/src-tauri/target/release/bundle/macos/hopssh.app

# Build the host-arch hop-agent into the desktop sidecar binaries dir.
desktop-build:
	@test -d vendor || (echo "Run 'make setup' first." && exit 1)
	@mkdir -p $(DESKTOP_DIR)/src-tauri/binaries
	go build -mod=vendor -ldflags='$(DESKTOP_LDFLAGS)' -o $(DESKTOP_AGENT) ./cmd/agent
	@echo "==> Built $(DESKTOP_AGENT)"

# Bundle the Tauri .app (debug-style: no signing, no notarization, no DMG).
# Use this for local dogfooding; CI's `make release` will sign + notarize.
desktop-app: desktop-build
	cd $(DESKTOP_DIR) && npm install --no-audit --no-fund
	cd $(DESKTOP_DIR) && npx tauri build --bundles app -- --locked
	@echo ""
	@echo "==> Built $(DESKTOP_APP_OUT)"
	@echo "    Launch with:  open $(DESKTOP_APP_OUT)"

# Run the agent + Tauri shell + Vite dev server live with hot reload.
desktop-dev: desktop-build
	cd $(DESKTOP_DIR) && npm install --no-audit --no-fund
	cd $(DESKTOP_DIR) && npx tauri dev -- --locked

# End-to-end smoke test of the local API surface.
desktop-smoke: desktop-build
	cd $(DESKTOP_DIR) && bash scripts/smoke-test.sh

# Wipe build artifacts (agent binary + Tauri target + Vite dist + node_modules
# kept on purpose — those are slow to rebuild).
desktop-clean:
	rm -rf $(DESKTOP_DIR)/src-tauri/target
	rm -rf $(DESKTOP_DIR)/dist
	rm -f $(DESKTOP_AGENT)
