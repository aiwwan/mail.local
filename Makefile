SHELL := /bin/zsh
GO ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BIN := macmini-panel
LDFLAGS := -X main.version=$(VERSION)

.PHONY: build check fmt vet jscheck test verify-version smoke release rollback clean

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) .

fmt:
	@out=$$(gofmt -l *.go); if [[ -n "$$out" ]]; then echo "需要 gofmt:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

jscheck:
	node --check web/app.js

test:
	$(GO) test -race -cover ./...

check: fmt vet jscheck test

# 发布一致性：工作区干净、HEAD 正好打了 tag、二进制版本与 tag 一致
verify-version: build
	@got=$$(./$(BIN) version | awk '{print $$2}'); \
	if [[ "$$got" != "$(VERSION)" ]]; then echo "版本不一致：二进制 $$got / 期望 $(VERSION)"; exit 1; fi; \
	if git rev-parse --git-dir >/dev/null 2>&1; then \
		tag=$$(git describe --tags --exact-match 2>/dev/null || true); \
		if [[ -z "$$tag" ]]; then echo "release 需要 HEAD 上有 tag（当前 $(VERSION)）"; exit 1; fi; \
		if [[ -n "$$(git status --porcelain)" ]]; then echo "工作区不干净，请先提交"; exit 1; fi; \
	fi

smoke:
	./scripts/smoke.sh

release: check verify-version
	./install.sh
	$(MAKE) smoke

rollback:
	./scripts/rollback.sh

clean:
	rm -f $(BIN) coverage.out
