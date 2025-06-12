.PHONY: test test-verbose test-coverage lint fmt vet clean install-tools

# Test the library
test:
	go test ./... -race

# Test with verbose output
test-verbose:
	go test ./... -race -v

# Test with coverage
test-coverage:
	go test ./... -race -coverprofile=coverage.out
	go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

# Run linter
lint:
	golangci-lint run

# Format code
fmt:
	go fmt ./...

# Run go vet
vet:
	go vet ./...

# Clean build artifacts
clean:
	rm -f coverage.out coverage.html

# Install development tools
install-tools:
	go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest

# Run all checks
check: fmt vet lint test

# Build examples
build-examples:
	go build -o bin/basic-example ./examples/basic 