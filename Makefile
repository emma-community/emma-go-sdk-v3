GO ?= go
# Hand-written packages only: generated code under gen/ is excluded from the
# coverage gate.
COVER_PKGS = $(shell $(GO) list ./... | grep -v '/gen/')

# Services generated from spec/processed/<service>.yaml into gen/<service>/
# with spec/codegen/<service>.yaml.
SERVICES = broker preset ofs catalog

# Minimum total coverage (percent) of the hand-written packages; make cover
# fails below it. Override to prove the gate: make cover COVER_MIN=101.
COVER_MIN ?= 90

.PHONY: all build vet test live cover lint vuln actionlint pin-check tidy-check generate generate-check

all: build vet lint test

build:
	$(GO) build ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test -race ./...

# Against dev, with ~/.emma/dev-sdk-cli.env; read-only unless EMMA_LIVE_PLAN,
# EMMA_LIVE_PRESET or EMMA_LIVE_ORDER is 1 (see live_test.go).
live:
	$(GO) test -tags live -race -count=1 ./...

cover:
	$(GO) test -race -covermode=atomic -coverprofile=coverage.out $(COVER_PKGS)
	@total="$$($(GO) tool cover -func=coverage.out | tail -1 | awk '{print $$NF}' | tr -d '%')"; \
	echo "total coverage $$total% (minimum $(COVER_MIN)%)"; \
	awk -v t="$$total" -v m="$(COVER_MIN)" 'BEGIN { exit !(t+0 >= m+0) }' || { echo "coverage $$total% is below $(COVER_MIN)%"; exit 1; }

lint:
	golangci-lint run ./...

# Known vulnerabilities reachable from this module (govulncheck pinned in
# tools/go.mod; needs the vulnerability database, so network access).
vuln:
	$(GO) tool -modfile=tools/go.mod govulncheck ./...

# Workflow syntax. Run as its own pinned module: actionlint v1.7.12 needs
# go.yaml.in/yaml/v4 v4.0.0-rc.3, which conflicts with the v4.0.0 that
# oapi-codegen pins in tools/go.mod, so it cannot be a tool there.
ACTIONLINT_VERSION ?= v1.7.12
actionlint:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

# Every action in a workflow is pinned to a 40-hex commit SHA (the tag goes in a
# comment); a moved tag must not run foreign code with our secrets.
pin-check:
	@bad="$$(grep -rnE '^[[:space:]-]*uses:' .github/workflows | grep -vE 'uses:[[:space:]]+[^@[:space:]]+@[0-9a-f]{40}([[:space:]]|$$)' || true)"; \
	if [ -n "$$bad" ]; then echo "actions not pinned to a commit SHA:"; echo "$$bad"; exit 1; fi

tidy-check:
	$(GO) mod tidy -diff

# Offline: spec/processed -> gen/. No network beyond the module cache.
generate:
	@for s in $(SERVICES); do \
		echo "oapi-codegen $$s"; \
		$(GO) tool -modfile=tools/go.mod oapi-codegen -config spec/codegen/$$s.yaml spec/processed/$$s.yaml || exit 1; \
	done

# CI: regenerate, then fail on any changed or new file (a hand-edited gen/ or
# spec/processed file, a forgotten make generate).
generate-check: generate
	@status="$$(git status --porcelain --untracked-files=all)"; \
	if [ -n "$$status" ]; then \
		echo "$$status"; git --no-pager diff --stat; \
		echo "gen/ differs from spec/processed: run make generate and commit the result"; \
		exit 1; \
	fi
