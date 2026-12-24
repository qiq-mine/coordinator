.PHONY: test vet web-test web-build build clean

test:
	go test -race ./...

vet:
	go vet ./...

web-test:
	pnpm --dir web test --run

web-build:
	pnpm --dir web build

build: web-build
	go build -o bin/coordinator ./cmd/coordinator

clean:
	rm -rf bin/ web/dist/
