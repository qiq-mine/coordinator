.PHONY: test vet web-test web-build check-dist build clean

check-dist:
	@test -f web/dist/index.html || (echo "error: web/dist/index.html not found; run 'make web-build' (or 'pnpm --dir web build') first" >&2; exit 1)

test: check-dist
	go test -race ./...

vet: check-dist
	go vet ./...

web-test:
	pnpm --dir web test --run

web-build:
	pnpm --dir web build

build: web-build
	go build -o bin/coordinator ./cmd/coordinator

clean:
	rm -rf bin/ web/dist/
