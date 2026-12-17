.PHONY: build test check run package

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/engxip ./cmd/engxip

test:
	go test ./...

check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }
	go vet ./...
	go test ./...

package:
	bash deploy/package.sh

run:
	bash scripts/dev.sh
