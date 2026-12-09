APP_NAME := a2matex-runtime
BUILD_DIR := bin
CONFIG ?= configs/config.yaml
VERSION ?= 0.4.0
COMMIT ?= unknown
BUILD_TIME ?= unknown
LDFLAGS := -X github.com/A2MaTex/a2matex-runtime/internal/buildinfo.Version=$(VERSION) \
	-X github.com/A2MaTex/a2matex-runtime/internal/buildinfo.Commit=$(COMMIT) \
	-X github.com/A2MaTex/a2matex-runtime/internal/buildinfo.BuildTime=$(BUILD_TIME)

.PHONY: build build-linux-x64 build-windows-x64 build-desktop-targets test fmt lint run migrate-up wire clean

build:
	mkdir -p $(BUILD_DIR)
	go build -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME) ./cmd/agent

build-linux-x64:
	mkdir -p $(BUILD_DIR)/linux-x64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "-s -w $(LDFLAGS)" -o $(BUILD_DIR)/linux-x64/$(APP_NAME) ./cmd/agent

build-windows-x64:
	mkdir -p $(BUILD_DIR)/win32-x64
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "-s -w $(LDFLAGS)" -o $(BUILD_DIR)/win32-x64/$(APP_NAME).exe ./cmd/agent

build-desktop-targets: build-linux-x64 build-windows-x64

test:
	go test ./...

fmt:
	gofmt -s -w cmd internal pkg

lint:
	golangci-lint run ./...

run:
	go run -buildvcs=false ./cmd/agent --config "$(CONFIG)"

migrate-up:
	go run -buildvcs=false ./cmd/agent --migrate-up

wire:
	wire ./cmd/agent

clean:
	go clean
