BINARY := json-server-go
PKG    := ./cmd/server

.PHONY: build run dev gendb hashpw tidy test clean fmt vet

build:
	go build -trimpath -ldflags "-s -w" -o bin/$(BINARY) $(PKG)
	go build -trimpath -ldflags "-s -w" -o bin/gendb ./cmd/gendb
	go build -trimpath -ldflags "-s -w" -o bin/hashpw ./cmd/hashpw

run: build
	./bin/$(BINARY) -config config.example.yaml -db db.example.json

dev:
	go run $(PKG) -config config.example.yaml -db db.example.json

# Regenerate db.json from schema.example.yaml. Override SEED for variations.
SEED ?= 42
gendb:
	go run ./cmd/gendb -schema schema.example.yaml -o db.json -seed $(SEED)

hashpw:
	@test -n "$(PW)" || (echo 'usage: make hashpw PW=yourpassword' && exit 2)
	@go run ./cmd/hashpw "$(PW)"

tidy:
	go mod tidy

test:
	go test ./...

fmt:
	gofmt -s -w .

vet:
	go vet ./...

clean:
	rm -rf bin dist logs/*.log
