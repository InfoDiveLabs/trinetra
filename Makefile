BIN=trinetra
CTL_BIN=trinetra-ctl
WEB_BIN=trinetra-web

.PHONY: test vet build plugins linux cross release release-prod validate fleet-e2e migration-e2e update-e2e rollout-e2e test-all test-scripts fmt

# The release matrix and its build flags (-trimpath, -buildvcs=false, CGO off,
#   pinned GOAMD64/GOARM, -s -w for prod) live in internal/releasebuild, driven
#   by `trinetra-release build`. The release workflow and `trinetra-release
#   cosign --rebuild` use the same code, so they cannot drift. Dev (beta) builds
#   keep symbols for stack traces and delve; prod (release-prod) strips them.
RELEASE_BUILD = go run ./cmd/trinetra-release build --out dist --version "$(VERSION)"

# VERSION is stamped into each binary via -ldflags -X (#107) so the core daemon
# and each plugin report their own compiled-in version over the control socket /
# in the UI. Derived from git (the tag on a release cut, else a describe of the
# nearest tag + commit, "-dirty" when the tree has uncommitted changes); falls
# back to "dev" outside a git checkout. Plain `go build` (no Makefile) leaves it
# empty and internal/version.String() falls back to build info -> "dev".
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
VERSION_LDFLAGS := -X github.com/InfoDiveLabs/trinetra/internal/version.Version=$(VERSION)

test:
	go test ./...
	cd sdk && go test -timeout 30m ./...

vet:
	go vet ./...
	cd sdk && go vet ./...

fmt:
	gofmt -l .

# build builds all three binaries for the host GOOS/GOARCH: trinetra (the
# daemon), trinetra-ctl (the interactive TUI plugin), and trinetra-web
# (the web UI plugin). None of them need a build tag. The daemon stays
# stdlib only because it does not import internal/web or internal/tui, not
# because of any tag. This is a dev build (unstripped); use release-prod for
# the optimized main-channel artifacts.
build:
	go build -ldflags "$(VERSION_LDFLAGS)" -o dist/$(BIN) ./cmd/trinetra
	go build -ldflags "$(VERSION_LDFLAGS)" -o dist/$(CTL_BIN) ./cmd/trinetra-ctl
	go build -ldflags "$(VERSION_LDFLAGS)" -o dist/$(WEB_BIN) ./cmd/trinetra-web

# plugins builds plugins/<id> into dist/plugins/<id>/ (host platform; PLUGIN_MATRIX=1
# adds linux amd64/arm64/arm). Limit it with PLUGINS="prometheus". SIGN=testkeys also signs with the
# TEST keys and packages into dist/plugins/packages/ for trinetra_testkeys builds only.
plugins:
	bash scripts/build-plugins.sh $(PLUGINS)

linux:
	GOOS=linux GOARCH=amd64 go build -o dist/$(BIN)-linux-amd64 ./cmd/trinetra
	GOOS=linux GOARCH=arm64 go build -o dist/$(BIN)-linux-arm64 ./cmd/trinetra

# cross builds the full release matrix: all three binaries (trinetra,
# trinetra-ctl, trinetra-web), each from its own ./cmd directory with
# no build tag, for linux amd64/arm64/arm. Linux is the only supported
# release target; darwin builds are dev/homelab convenience only and use
# plain `make build` on the host GOOS/GOARCH instead. Output is the prod
# profile unless RELEASE_BUILD_FLAGS=--dev (the release target sets it).
cross:
	$(RELEASE_BUILD) $(RELEASE_BUILD_FLAGS)

# release is the BETA/preview cut (unstripped, debuggable): the 9 linux
# release binaries plus a dist/checksums.txt covering every artifact, so
# sha256sum -c checksums.txt verifies a downloaded binary against the same
# file the release page links. Used for the develop-branch vX.Y.Z-beta.N
# prereleases. rm -f first so a re-run never appends onto (or hashes) a stale
# checksums.txt from a previous invocation.
release: RELEASE_BUILD_FLAGS := --dev
release: cross
	rm -f dist/checksums.txt
	cd dist && sha256sum trinetra*-linux-* > checksums.txt

# release-prod is the PRODUCTION (main) cut: identical artifact set and
# checksums as release, but every binary is fully optimized (stripped with
# -s -w and built with -trimpath) for the smallest, reproducible download.
# Use this for the stable vX.Y.Z releases cut off main; use plain release for
# beta prereleases so field debugging stays possible.
release-prod: RELEASE_BUILD_FLAGS :=
release-prod: cross
	rm -f dist/checksums.txt
	cd dist && sha256sum trinetra*-linux-* > checksums.txt

validate:
	bash test/docker/scenarios.sh

# fleet-e2e runs the multi-container fleet mode test (master, two children,
# a solo host, mock Telegram) against the real binary. Needs Docker; ~6 min.
fleet-e2e:
	bash test/docker/fleet/run.sh

# migration-e2e installs the last serverwatch-named build on a systemd
# container, gives it real state, then runs `trinetra install` and checks the
# in-place migration (see test/docker/migration/run.sh). Needs Docker with
# privileged containers; about 1 min after the image build.
migration-e2e:
	bash test/docker/migration/run.sh

# update-e2e exercises the signed self-update path end to end against a
# systemd container (see test/docker/update/run.sh). Needs Docker with
# privileged containers.
update-e2e:
	bash test/docker/update/run.sh

# rollout-e2e rolls a signed release out across a master and four children in
# stages (see test/docker/rollout/run.sh). Needs Docker with Compose v2+.
rollout-e2e:
	bash test/docker/rollout/run.sh

# test-all runs every check unattended (gofmt, vet, race tests, build, then
# the fleet, migration and update docker suites, concurrently) and writes
# per-stage logs plus a summary under .test-results/. ARGS=--quick skips
# docker; ARGS=--serial runs the docker suites one at a time. Every stage is
# also logged to ~/.cache/trinetra/test-history.tsv (see CONTRIBUTING.md).
test-all:
	bash scripts/test-all.sh $(ARGS)

# test-scripts checks test-all.sh's Ctrl-C handling with stub suites (no Docker).
test-scripts:
	bash scripts/test-all-signals.sh
