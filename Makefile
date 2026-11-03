.PHONY: test vet build integration singbox
test:
	go test -race -count=1 ./...
vet:
	go vet ./...
build:
	CGO_ENABLED=0 go build -o bin/turnrelay-udp ./cmd/turnrelay-udp
	CGO_ENABLED=0 go build -o bin/turnrelay-server ./cmd/turnrelay-server
	CGO_ENABLED=0 go build -o bin/turnrelay-proxy ./cmd/turnrelay-proxy
# Docker interop test against coturn, the unmodified anton48 SRTP server and
# a real WireGuard. Manual, not part of go test.
integration:
	bash test/integration/run.sh
singbox:
	cd singbox && go vet ./... && go test -race -count=1 ./...

.PHONY: check-app check-tray check-latest
APP_TAGS := with_wireguard,with_gvisor,with_quic

check-app:
	cd app && go vet -tags "$(APP_TAGS)" ./...
	cd app && go test -race -count=1 -tags "$(APP_TAGS)" ./...
	cd app && go build -tags "$(APP_TAGS)" -o ../bin/turnrelay .

check-tray:
	cd tray && go vet ./... && go test -race -count=1 ./...
	cd tray && go build -o ../bin/turnrelay-tray .

# Replacements in singbox/go.mod are ignored by importing modules. Only
# replace the adapter under test, so its declared core version must work.
check-latest:
	@set -e; dir=$$(mktemp -d); trap 'rm -f "$$dir/go.mod" "$$dir/go.sum"; rmdir "$$dir"' EXIT; \
	adapter=github.com/romanrublev/turnrelay/singbox; \
	cd "$$dir"; go mod init example.org/turnrelay-check; \
	go mod edit -replace="$$adapter=$(CURDIR)/singbox"; \
	go get -t "$$adapter" github.com/sagernet/sing-box@latest; \
	go list -m github.com/romanrublev/turnrelay github.com/sagernet/sing-box; \
	go test -race -count=1 "$$adapter"
