.PHONY: build lint test test-e2e format run

build:
	go build -o bin/reqpad ./cmd/reqpad

lint:
	golangci-lint run ./...

test:
	go test -race ./...

test-e2e:
	cd e2e && npm test

format:
	gofmt -w . && goimports -w .

run: build
	./bin/reqpad -listen 127.0.0.1:8090 -scenarios examples/scenarios -logs examples/logs
