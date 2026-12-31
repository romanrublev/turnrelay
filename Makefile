.PHONY: test vet build integration singbox bench graph
test:
	go test -race -count=1 ./...
vet:
	go vet ./...
build:
	CGO_ENABLED=0 go build ./...
integration:
	bash test/integration/run.sh
singbox:
	cd singbox && go vet ./... && go test -race -count=1 ./...
bench:
	go test -run '^$$' -bench . -benchmem -count=5 . ./mux
graph:
	@deps=$$(go list -deps .) || exit 1; \
	if echo "$$deps" | grep -E '^github.com/(sagernet|xtls|bogdanfinn|xtaci)/'; then echo 'unexpected dependency of core'; exit 1; fi

.PHONY: xray xray-providers xray-main xray-tip consumers mihomo check-latest check
xray:
	cd xray && go vet ./... && go test -race -count=1 ./...
xray-providers xray-main xray-tip mihomo:
	bash test/compat/check.sh $@
consumers:
	python3 test/compat/consumer.py
check-latest:
	bash test/compat/check.sh latest-sing-box
check: graph vet test build xray singbox
	@set -e; for dir in . xray singbox; do (cd "$$dir" && go mod verify && go mod tidy -diff); done

.PHONY: soak
SOAK ?= 24h
soak:
	TURNRELAY_SOAK=$(SOAK) go test -timeout=0 -count=1 -v -run '^TestSoak$$' .

.PHONY: mixed
mixed:
	bash test/compat/mixed.sh

.PHONY: impairment
impairment:
	bash test/compat/impairment.sh

.PHONY: candidate
candidate:
	python3 test/compat/consumer.py --candidate

.PHONY: inventory
inventory:
	@python3 test/compat/inventory.py

.PHONY: release-check release-stage
release-check:
	python3 -B -m unittest discover -s test/compat
	python3 test/compat/consumer.py --release
release-stage:
	python3 test/compat/consumer.py --stage

.PHONY: api-check
api-check:
	@set -e; out=$$(mktemp); trap 'rm -f "$$out"' EXIT; \
	go run ./test/compat/testdata/api > "$$out"; \
	diff -u test/compat/testdata/api/v1.txt "$$out"
	bash test/compat/host.sh

.PHONY: notices
notices:
	@set -e; os=$$(go env GOOS); arch=$$(go env GOARCH); \
	python3 test/compat/inventory.py --bundle "dist/notices/$$os-$$arch.zip"

.PHONY: xray-dynamic xray-mkcp-providers xray-paired xray-finalmask xray-compare xray-transports xray-nodes check-xray-examples
xray-dynamic:
	cd examples/xray-dynamic && GOWORK=off go run -mod=readonly .
xray-mkcp-providers:
	@sh experiments/xray-finalmask/providers.sh
xray-paired:
	cd examples/xray-paired && GOWORK=off go run -mod=readonly .
xray-finalmask:
	cd experiments/xray-finalmask && GOWORK=off go test -mod=readonly -race -v -count=1 -timeout=90s ./...
xray-compare:
	@sh experiments/xray-finalmask/compare.sh
xray-transports:
	@sh experiments/xray-finalmask/transports.sh
xray-nodes:
	@python3 experiments/xray-finalmask/nodes.py
check-xray-examples:
	@set -e; export GOWORK=off; \
	adapter=$$(cd examples/xray-paired && go list -mod=readonly -m -f '{{.Version}}' github.com/romanrublev/turnrelay/xray); \
	expected=$$(python3 -c 'import json; print(json.load(open("release/versions.json"))["xray"])'); \
	[ "$$adapter" = "$$expected" ] || { echo "paired example selects xray/$$adapter, expected xray/$$expected" >&2; exit 1; }; \
	pin=$$(cd xray && go list -mod=readonly -m github.com/xtls/xray-core); \
	for dir in examples/xray-paired examples/xray-dynamic experiments/xray-finalmask; do \
		selected=$$(cd "$$dir" && go list -mod=readonly -m github.com/xtls/xray-core); \
		[ "$$selected" = "$$pin" ] || { echo "$$dir selects $$selected, expected $$pin" >&2; exit 1; }; \
		(cd "$$dir" && go mod tidy -diff && go mod verify && go vet -mod=readonly ./...); \
	done
	cd examples/xray-paired && GOWORK=off go test -mod=readonly -race -count=1 -timeout=90s ./...
	cd examples/xray-dynamic && GOWORK=off go test -mod=readonly -race -count=1 -timeout=90s ./...
	$(MAKE) xray-paired xray-finalmask xray-mkcp-providers
