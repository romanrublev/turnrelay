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
