.DEFAULT_GOAL := check
export GOTOOLCHAIN := go$(strip $(shell cat .go-version))

# Discover checked-in projects, including new plugins outside link/.
GO_MODULES := $(patsubst %/go.mod,%,$(wildcard $(shell git ls-files '*/go.mod')))
# A plugin with a missing npm lockfile must still reach npm ci.
TS_PROJECT_FILES := $(wildcard $(shell git ls-files '*/package-lock.json' '*/tsdown.config.*' ':!link/rcp/testdata/host/package-lock.json' ':!link/messageport/test/electron/package-lock.json'))
TS_PACKAGES := $(sort $(patsubst %/,%,$(dir $(TS_PROJECT_FILES))))
RUST_CRATES := $(patsubst %/Cargo.toml,%,$(wildcard $(shell git ls-files 'link/*/Cargo.toml')))

.PHONY: setup fmt fmt-check check test go-check go-vet go-test rust-check rust-fmt-check rust-clippy rust-test ts-setup typecheck ts-test list-go list-ts list-rust
.PHONY: integration integration-tcp integration-ssh integration-quic integration-grpc integration-webrtc integration-peer-group integration-websocket integration-rcp
.PHONY: integration-rcp-hosts integration-rcp-direct integration-rcp-relay

setup: ts-setup
	npm ci
	npm ci --prefix link/rcp/testdata/host

ts-setup:
	@set -e; for pkg in $(TS_PACKAGES); do npm ci --prefix "$$pkg"; done

fmt fmt-check:
	node scripts/format.mjs $@

check: fmt-check go-vet typecheck test

test: go-test ts-test

go-check: go-vet go-test

go-vet:
	@set -e; for mod in $(GO_MODULES); do sh scripts/in-go-module.sh "$$mod" go vet -mod=readonly ./...; done

go-test:
	@set -e; for mod in $(GO_MODULES); do sh scripts/in-go-module.sh "$$mod" go test -mod=readonly -short ./...; done

integration: integration-messageport integration-tcp integration-ssh integration-quic integration-grpc integration-webrtc integration-websocket integration-rcp $(if $(MDNS_TEST_INTERFACE),integration-peer-group)

integration-websocket:
	sh scripts/in-go-module.sh link/websocket go build -mod=readonly -o /dev/null ./cmd/link-websocket
	sh scripts/in-go-module.sh link/websocket node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs

integration-peer-group:
	@test -n "$$MDNS_TEST_INTERFACE" || { echo "Set MDNS_TEST_INTERFACE to the multicast interface for the ring test" >&2; exit 1; }
	# Build before starting the timed three-host test on a cold runner.
	cd link/tcp && go build -mod=readonly -o /dev/null ./cmd/link-tcp
	cd discovery/mdns && go build -mod=readonly -o /dev/null ./cmd/discover-mdns
	cd group/peer && go build -mod=readonly -o /dev/null ./cmd/peer-group
	node --test --test-reporter=./scripts/integration-reporter.mjs group/peer/test/ring.test.mjs

integration-rcp: integration-rcp-hosts integration-rcp-direct integration-rcp-relay

integration-rcp-hosts:
	@host=$$(cd link/rcp/testdata/host && node -p "require.resolve('@arcships/rutis-host-'+process.platform+'-'+process.arch+'/bin/rutis-host')") && \
		RUTIS_HOST="$$host" sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -count=1 -skip '^Test(GoFaultMatrix|RCPHostMatrix)$$' ./...

integration-rcp-direct integration-rcp-relay:
	sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -v -count=1 -run '^TestGoFaultMatrix$$/^$(patsubst integration-rcp-%,%,$@)$$' .

integration-quic:
	sh scripts/in-go-module.sh link/quic go build -mod=readonly -o /dev/null ./cmd/link-quic
	sh scripts/in-go-module.sh link/quic node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs

integration-grpc:
	@host=$$(cd link/tcp/node && node -p "require.resolve('@arcships/rutis-host-'+process.platform+'-'+process.arch+'/bin/rutis-host')") && \
		RUTIS_HOST="$$host" sh scripts/in-go-module.sh link/grpc go test -mod=readonly -race -count=1 ./...

integration-ssh:
	sh scripts/in-go-module.sh link/ssh go build -mod=readonly ./cmd/link-ssh ./testdata/signer ../tcp/cmd/link-tcp
	sh scripts/in-go-module.sh link/ssh node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.mjs test/reverse.mjs test/isolation.mjs

integration-tcp:
	# Warm the Go build cache before the timed host tests start.
	sh scripts/in-go-module.sh link/tcp go build -mod=readonly ./cmd/link-tcp ./test/fixtures/mounter
	sh scripts/in-go-module.sh link/tcp npm --prefix node run test:integration

integration-webrtc:
	sh scripts/in-go-module.sh link/webrtc npm --prefix web run test:integration

typecheck:
	@set -e; for pkg in $(TS_PACKAGES); do echo "Typecheck $$pkg"; npm run typecheck --prefix "$$pkg"; done

ts-test:
	node --test scripts/prepare-link-config.test.mjs
	@set -e; for pkg in $(TS_PACKAGES); do echo "Test $$pkg"; npm run test:unit --prefix "$$pkg"; done

list-go:
	@printf '%s\n' $(GO_MODULES)

list-ts:
	@printf '%s\n' $(TS_PACKAGES)

list-rust:
	@printf '%s\n' $(RUST_CRATES)

rust-fmt-check:
	@set -e; for crate in $(RUST_CRATES); do cargo fmt --manifest-path "$$crate/Cargo.toml" --all -- --check; done

rust-clippy:
	@set -e; for crate in $(RUST_CRATES); do cargo clippy --locked --manifest-path "$$crate/Cargo.toml" --all-targets -- -D warnings; done

rust-test:
	@set -e; for crate in $(RUST_CRATES); do cargo test --locked --manifest-path "$$crate/Cargo.toml"; done

rust-check: rust-fmt-check rust-clippy rust-test

.PHONY: integration-rcp-mobile
integration-rcp-mobile:
	sh scripts/test-rcp-mobile.sh

.PHONY: integration-rcp-host-matrix
integration-rcp-host-matrix:
	sh scripts/test-rcp-host-matrix.sh

.PHONY: integration-rcp-candidate
integration-rcp-candidate:
	sh scripts/test-rcp-candidate.sh

.PHONY: integration-messageport
integration-messageport:
	npm ci --prefix link/page
	node --test link/messageport/test/browser.mjs

.PHONY: integration-messageport-android
integration-messageport-android:
	npm run build --prefix link/page
	npm run build --prefix link/messageport
	cd link/messageport/android && ../../rcp/kotlin/gradlew assembleRelease connectedDebugAndroidTest
