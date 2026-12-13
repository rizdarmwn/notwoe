VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

build:
	go build -ldflags "$(LDFLAGS)" -o notwoe .

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

cross:
	GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-windows-amd64.exe .
	GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o notwoe-darwin-arm64 .
	GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-darwin-amd64 .
	GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-linux-amd64 .
	GOOS=linux GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o notwoe-linux-arm64 .

clean:
	rm -f notwoe notwoe-*.exe notwoe-windows-* notwoe-darwin-* notwoe-linux-*

.PHONY: build test vet fmt cross clean
