set shell := ["bash", "-uc"]

# Start the Wails GUI dev server
dev:
	wails3 task dev

# Build the Wails GUI application for this platform (output: bin/)
build-gui:
	wails3 task build

# Regenerate Wails TypeScript bindings
bindings:
	wails3 generate bindings -clean=true -ts

# Build the CLI binary (output: bin/dmm-cli)
build-cli:
	go build -o bin/dmm-cli ./cmd/cli

# Test tasks
# Run all Go tests

test:
	go test ./...

# Run all Go tests with race detector

test-race:
	go test -race ./...

# Regenerate the CLI golden transcripts in cmd/cli/commands/testdata
golden:
	go test ./cmd/cli/commands/ -update

lint *args:
	golangci-lint run {{args}}

# Install frontend dependencies (pnpm)
install-frontend:
	cd frontend && pnpm ci

# Run the React dev server
frontend-dev:
	install-frontend
	cd frontend && pnpm dev

# Lint with eslint
frontend-lint *args: install-frontend
	cd frontend && pnpm lint {{args}}

# Run the vitest suite once
frontend-test: install-frontend
	cd frontend && pnpm test

# Run the vitest suite with the coverage thresholds
frontend-coverage: install-frontend
	cd frontend && pnpm test:coverage

# Typecheck (tsc -b) and build the production bundle
frontend-build: install-frontend
	cd frontend && pnpm build

# CI task: run tests, build CLI and GUI
ci:
	test
	test-race
	build-cli
	build-gui

# Optional cross-compilation tasks (examples from AGENTS.md)
cross-linux-amd64:
	GOOS=linux GOARCH=amd64 go build -o bin/dmm-cli-linux-amd64 ./cmd/cli
cross-darwin-arm64:
	GOOS=darwin GOARCH=arm64 go build -o bin/dmm-cli-darwin-arm64 ./cmd/cli

# --- CI checks ---

# Lint, test and build the frontend
check-frontend: frontend-lint frontend-test frontend-build

# Vet and test the Go packages (the root package embeds frontend/dist, so it is skipped)
check-backend:
	go vet ./internal/... ./pkg/... ./cmd/...
	go test ./internal/... ./pkg/... ./cmd/...

# --- Release ---

# Install the Wails CLI pinned to the go.mod version
install-wails:
	go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0

# Write this version's release notes into dist/ (this is what CI uses as the release body)
changelog tag:
	bash scripts/changelog.sh {{tag}} dist/CHANGELOG.md

# Same, plus prepend the entry to the root CHANGELOG.md
changelog-full tag:
	bash scripts/changelog.sh {{tag}} dist/CHANGELOG.md --full

# Build one cross-compiled CLI binary into dist/ (release matrix)
cli-bin tag os arch:
	bash scripts/release.sh cli {{tag}} {{os}} {{arch}}

# Build every CLI binary, then write the changelog and SHA256SUMS
release tag:
	bash scripts/release.sh cli-all {{tag}}

# Build the macOS universal app and pack it into a DMG and updater zip (macOS only)
dmg tag:
	bash scripts/release.sh dmg {{tag}}

# Build the Windows GUI and NSIS installer (Windows only)
win-installer tag:
	bash scripts/release.sh windows {{tag}}

# Write dist/SHA256SUMS for the release artifacts
checksums:
	bash scripts/release.sh checksums
