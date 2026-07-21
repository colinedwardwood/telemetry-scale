.PHONY: build test test-race vet run docker compose-up compose-down clean

BIN := bin/telemetry-scale
CONFIG ?= config.example.yaml

build:
	mkdir -p bin
	go build -o $(BIN) ./cmd/telemetry-scale

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

run: build
	./$(BIN) -config $(CONFIG)

docker:
	docker build -t telemetry-scale:local .

compose-up:
	docker compose up --build -d

compose-down:
	docker compose down

clean:
	rm -rf bin
