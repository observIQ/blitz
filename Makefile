SHELL := /bin/bash

.PHONY: tools test lint lint-global-logger security all man man-check release release-test generate-o11y generate-o11y-check test-embedded test-examples proto proto-check proto-breaking

WEAVER_IMAGE ?= otel/weaver:v0.19.0

# Run by version, not as a go.mod tool, so buf's dependencies stay out of
# go.mod. buf.gen.yaml pins protoc-gen-go.
BUF ?= go run github.com/bufbuild/buf/cmd/buf@v1.76.0
# The commit proto-breaking compares the schema with: where this branch left
# main, so a schema change that landed there since does not count.
PROTO_BASE ?= $(shell git merge-base origin/main HEAD)

TOOLS := \
    github.com/securego/gosec/v2/cmd/gosec@latest \
    github.com/mgechev/revive@latest \
    github.com/cpuguy83/go-md2man/v2@latest

all: install-tools test lint security

install-tools:
	go get -tool github.com/securego/gosec/v2/cmd/gosec
	go get -tool github.com/mgechev/revive
	go get -tool github.com/cpuguy83/go-md2man/v2
	go tool -n gosec >/dev/null
	go tool -n revive >/dev/null
	go tool -n go-md2man >/dev/null

test:
	go test ./...

# test-race runs the full suite under the race detector. CI gates on this
# target so data races in production code fail the build. Requires a C
# toolchain (the race detector needs cgo). Tests that go over many simulated
# environments can take longer than the 10 minutes that Go allows a package.
test-race:
	go test -race -timeout 45m ./...

lint:
	go tool revive -config .revive.toml -formatter friendly ./...

# lint-global-logger fails if any non-test Go file uses zap.L() / zap.S().
# Components must log through an injected *zap.Logger.
lint-global-logger:
	bash ./scripts/check-no-global-logger.sh

# G103 is off for generated protobuf code, which reads its descriptor through
# package unsafe.
security:
	go tool gosec --exclude-rules='proto/.*\.pb\.go$$:G103' ./...

build:
	go build -o blitz ./cmd/blitz

tidy:
	go mod tidy
	@set -e; for dir in $(EXAMPLE_MODULES); do (cd $$dir && go mod tidy); done

bench:
	go test -bench=. ./...

# Runs the embedded-library tests under -tags embed_library. The
# canonical data_library/ lives inside the embeddedlibrary package so
# //go:embed picks it up directly — no separate staging step needed.
test-embedded:
	go test -tags embed_library ./generator/filegen/embeddedlibrary/... ./generator/filegen/...

# Examples that are modules of their own, so that Blitz does not get their
# dependencies. The ./... of the other targets leaves them out. -mod=mod lets them
# follow when an update raises a version in the go.mod of Blitz.
EXAMPLE_MODULES := sdk/go/examples/medicaldevices

test-examples:
	@set -e; root=$$PWD; revive=$$(go tool -n revive); gosec=$$(go tool -n gosec); for dir in $(EXAMPLE_MODULES); do \
		echo "Checking $$dir..."; \
		(cd $$dir && go vet -mod=mod ./... && $$revive -config $$root/.revive.toml -formatter friendly ./... && GOFLAGS=-mod=mod $$gosec -quiet ./... && go test -race -mod=mod ./...); \
	done

man:
	bash ./scripts/gen-man.sh

# CI helper: regenerate man pages and fail if the repo becomes dirty
man-check: man
	@echo "Verifying generated man pages are up to date..."
	@git diff --quiet || (echo "Man pages are out of date. Run 'make man' and commit the changes." && git --no-pager status --porcelain && exit 1)

completion:
	@echo "Generating bash and zsh completion scripts..."
	@mkdir -p package/completions
	@go run ./cmd/blitz completion bash > package/completions/blitz.bash || (echo "Failed to generate bash completion script. Ensure blitz binary can be built." && exit 1)
	@go run ./cmd/blitz completion zsh > package/completions/blitz.zsh || (echo "Failed to generate zsh completion script. Ensure blitz binary can be built." && exit 1)
	@echo "✓ Bash and zsh completions generated successfully"

# CI helper: regenerate completions and fail if the repo becomes dirty
completion-check: completion
	@echo "Verifying generated completion scripts are up to date..."
	@git diff --quiet || (echo "Completion scripts are out of date. Run 'make completion' and commit the changes." && git --no-pager status --porcelain && exit 1)

generate-o11y-check: generate-o11y
	@echo "Verifying generated metric code is up to date..."
	@git diff --quiet || (echo "Generated metric code is out of date. Run 'make generate-o11y' and commit the changes." && git --no-pager status --porcelain && exit 1)

generate-o11y:
	@echo "Discovering metric registries..."
	@set -e; for manifest in $$(find . -name "registry_manifest.yaml" -path "*/monitoring/registry_manifest.yaml" | sort); do \
		registry_path=$$(dirname $$(dirname $$manifest) | sed 's|^\./||'); \
		depth=$$(echo "$$registry_path" | tr '/' '\n' | wc -l | tr -d ' '); \
		rel_path=""; \
		for i in $$(seq 1 $$depth); do rel_path="../$$rel_path"; done; \
		echo "Generating metrics for $$registry_path..."; \
		docker run --rm --user $$(id -u):$$(id -g) -v ${PWD}:/workspace -w /workspace/$$registry_path $(WEAVER_IMAGE) registry check --registry=./monitoring; \
		docker run --rm --user $$(id -u):$$(id -g) -v ${PWD}:/workspace -w /workspace/$$registry_path $(WEAVER_IMAGE) registry generate --registry=./monitoring --templates=$${rel_path}weaver/templates --config=$${rel_path}weaver-go.yaml go .; \
		docker run --rm --user $$(id -u):$$(id -g) -v ${PWD}:/workspace -w /workspace/$$registry_path $(WEAVER_IMAGE) registry generate --registry=./monitoring --templates=$${rel_path}weaver/templates --config=$${rel_path}weaver-markdown.yaml markdown .; \
		echo "✓ Generated $$registry_path/monitoring.go and $$registry_path/monitoring.md"; \
	done
	@go fmt ./...

# Lint the .proto files and regenerate the Go code beside them.
proto:
	$(BUF) lint
	$(BUF) generate

# CI helper: regenerate the protobuf code and fail if it differs from what is
# committed, or if a generated file was never added.
proto-check: proto
	@echo "Verifying generated protobuf code is up to date..."
	@(git diff --quiet -- proto && test -z "$$(git ls-files --others --exclude-standard -- proto)") || (echo "Generated protobuf code is out of date. Run 'make proto' and commit the changes." && git --no-pager status --porcelain -- proto && exit 1)

# Fail if the schema breaks a reader or writer built from PROTO_BASE. The base
# goes through a tar stream because buf cannot read a git worktree.
proto-breaking:
	@git rev-parse --verify --quiet "$(PROTO_BASE)^{commit}" >/dev/null || (echo "PROTO_BASE '$(PROTO_BASE)' is not a commit in this clone. Fetch origin/main, or set PROTO_BASE." && exit 1)
	@if git cat-file -e "$(PROTO_BASE):buf.yaml" 2>/dev/null; then \
		set -o pipefail; git archive "$(PROTO_BASE)" buf.yaml proto | $(BUF) breaking --against '-#format=tar'; \
	else \
		echo "$(PROTO_BASE) has no schema to compare with."; \
	fi

release-test:
	@source ./scripts/set-build-host.sh && goreleaser release --clean --skip=publish --parallelism=2 --skip=sign --snapshot

