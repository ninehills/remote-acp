BINARY := $(CURDIR)/remote-acp
VERSION ?= $(shell git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null | sed -nE 's/^v([0-9]+\.[0-9]+\.[0-9]+)$$/\1/p')
LDFLAGS := -s -w $(if $(VERSION),-X github.com/ninehills/remote-acp/internal/agent.Version=$(VERSION))
# 固定 v0.6.0 的提交，避免 uvx 每次联网解析标签。
TCK := uvx --from git+https://github.com/agentclientprotocol/acp-tck@9ac481c8f418471fe53cc3305990cba219f8345c acp-tck
ifneq ($(TCK_MCP),1)
TCK_FILTER := -k 'not test_agent_connects_to_the_stdio_mcp_server and not test_session_options_with_a_session_id_does_not_connect_mcp_servers'
endif
TCK_codex = --env "$${REMOTE_ACP_ENV:-}"
TCK_agy = --project "$${REMOTE_ACP_PROJECT:-}" --conversation "$${REMOTE_ACP_TEST_CONVERSATION:-}"
export REMOTE_ACP_TEST_BINARY := $(BINARY)
.PHONY: build check race e2e e2e-selection e2e-attachments tck tck-cli tck-codex tck-agy tck-live-codex tck-live-agy

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o "$(BINARY)" ./cmd/remote-acp

check: build
	@test -z "$(gofmt -l cmd internal tests)" || { gofmt -l cmd internal tests; exit 1; }
	go vet ./...
	golangci-lint run ./...
	REMOTE_ACP_LIVE= go test -count=1 ./...

race:
	@set -eu; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	go build -race -o "$$tmp/remote-acp" ./cmd/remote-acp; \
	GORACE=atexit_sleep_ms=0 REMOTE_ACP_LIVE= REMOTE_ACP_TEST_BINARY="$$tmp/remote-acp" go test -race -v -count=1 ./tests

e2e: build
	REMOTE_ACP_LIVE=codex go test -timeout 15m -v -count=1 -run '^(TestCloud|TestCodexInvalidEnv|TestCodexMidTurnCancel)$$' ./tests
	REMOTE_ACP_LIVE=agy go test -timeout 20m -v -count=1 -run '^(TestCloud|TestAGY.*)$$' ./tests

e2e-attachments: build
	REMOTE_ACP_LIVE=codex go test -timeout 12m -v -count=1 -run '^TestCloudAttachments$$' ./tests
	REMOTE_ACP_LIVE=agy go test -timeout 12m -v -count=1 -run '^TestCloudAttachments$$' ./tests

e2e-selection: build
	@test -n "$$REMOTE_ACP_TEST_ENV_NAME" && test -n "$$REMOTE_ACP_TEST_PROJECT_NAME" || { echo "请设置 REMOTE_ACP_TEST_ENV_NAME 和 REMOTE_ACP_TEST_PROJECT_NAME"; exit 1; }
	REMOTE_ACP_LIVE=codex REMOTE_ACP_TEST_TARGET="$$REMOTE_ACP_TEST_ENV_NAME" go test -timeout 14m -v -count=1 -run '^TestRuntimeSelection$$' ./tests
	REMOTE_ACP_LIVE=agy REMOTE_ACP_TEST_TARGET="$$REMOTE_ACP_TEST_PROJECT_NAME" go test -timeout 14m -v -count=1 -run '^TestRuntimeSelection$$' ./tests

tck:
	@$(MAKE) -j2 tck-codex tck-agy

tck-cli:
	@umask 077 && mkdir -p .local/verify && CGO_ENABLED=0 go test -c -o .local/verify/tck-cli ./tests

tck-codex tck-agy: tck-%: build tck-cli
	@sh scripts/tck-local.sh "$*" "$(BINARY)" $(TCK) $(TCK_FILTER)

tck-live-codex tck-live-agy: tck-live-%: build
	@echo "云端 TCK ($*) · 多次调用真实后端并消耗额度"
	umask 077 && mkdir -p .local/verify
	umask 077 && $(TCK) $(TCK_FILTER) --protocol-version 1 --timeout 180 --test-timeout 540 --close-grace 5 \
		--cancel-prompt 'Write a 2000-word overview of rainbows. Do not use any tools.' \
		--subagent-prompt 'Say hello without tools or delegation.' \
		--subagent-cancel-prompt 'Write a long explanation of rainbows without tools or delegation.' \
		--report-json "$(CURDIR)/.local/verify/$*-tck.json" \
		-- "$(BINARY)" "$*" $(TCK_$*) --db "$(CURDIR)/.local/verify/$*-tck.sqlite"
