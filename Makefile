.PHONY: build lint test format run

build:
	go build -o bin/reqpad ./cmd/reqpad

lint:
	golangci-lint run ./...

test:
	go test -race ./...

format:
	gofmt -w . && goimports -w .

run: build
	./bin/reqpad -listen 127.0.0.1:8090 -scenarios examples/scenarios -logs examples/logs
