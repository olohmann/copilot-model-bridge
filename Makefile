BINARY_NAME := copilot-model-bridge
BUILD_DIR := bin
INSTALL_DIR := $(HOME)/.local/bin
MAIN_PKG := ./cmd/server

VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build install uninstall test test-race test-integration test-e2e vet lint clean run docker-build mac-test mac-app mac-dmg mac-release mac-release-dry help

all: build ## Build the binary (default)

build: ## Build the binary to bin/
	@mkdir -p $(BUILD_DIR)
	go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PKG)

install: build ## Install to ~/.local/bin
	@mkdir -p $(INSTALL_DIR)
	cp $(BUILD_DIR)/$(BINARY_NAME) $(INSTALL_DIR)/$(BINARY_NAME)
	@echo "Installed $(INSTALL_DIR)/$(BINARY_NAME)"

uninstall: ## Remove from ~/.local/bin
	rm -f $(INSTALL_DIR)/$(BINARY_NAME)
	@echo "Removed $(INSTALL_DIR)/$(BINARY_NAME)"

test: ## Run unit and integration tests (no network or token needed)
	go test ./...

test-race: ## Run unit and integration tests with the race detector
	go test -race ./...

test-integration: ## Run only the integration tests (full server against a fake Copilot API)
	go test -race -v ./test/integration/

test-e2e: build ## Run end-to-end integration tests (requires GITHUB_TOKEN or gh auth login)
	go test -tags e2e -v -timeout 10m ./test/e2e/

vet: ## Run go vet
	go vet ./...

lint: vet ## Run linters (go vet)

clean: ## Remove build artifacts
	rm -rf $(BUILD_DIR)

run: build ## Build and run the server
	$(BUILD_DIR)/$(BINARY_NAME)

docker-build: ## Build Docker image (use VERSION=x.y.z to set version)
	docker build --build-arg VERSION=$(VERSION) -t $(BINARY_NAME):$(VERSION) .

mac-test: ## Run the macOS app's GHCPCore tests
	swift test --package-path macos/GHCPCore

mac-app: ## Build GHCP.app into macos/build (DEVELOPER_ID/TEAM_ID to sign)
	VERSION=$(VERSION) macos/scripts/build-app.sh

mac-dmg: mac-app ## Package (and, with credentials, notarize) the DMG
	VERSION=$(VERSION) macos/scripts/package-dmg.sh

mac-release: ## Sign, notarize and publish the macOS app for an existing release (VERSION=x.y.z)
	@case "$(VERSION)" in dev|"") echo "usage: make mac-release VERSION=x.y.z" >&2; exit 1;; esac
	macos/scripts/release.sh $(VERSION)

mac-release-dry: ## Dry run of mac-release (VERSION=x.y.z, default 0.0.0): no notarization or uploads
	macos/scripts/release.sh $(if $(filter dev,$(VERSION)),0.0.0,$(VERSION)) --dry-run

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'
