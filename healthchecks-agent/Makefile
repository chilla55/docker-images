.PHONY: test build linux
VERSION := $(shell cat VERSION)

test:
	go test -race -count=1 ./...
	go vet ./...

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o healthchecks-agent .

linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o dist/healthchecks-agent-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o dist/healthchecks-agent-linux-arm64 .
	cd dist && sha256sum healthchecks-agent-linux-* > SHA256SUMS
