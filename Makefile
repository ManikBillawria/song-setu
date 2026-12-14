.PHONY: build run test lint fmt

build:
	go build -o bin/song-setu ./cmd/server

run:
	go run ./cmd/server

test:
	go test -count=1 -race ./...

lint:
	test -z "$$(gofmt -l .)"
	go vet ./...

fmt:
	gofmt -w .
