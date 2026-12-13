VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/rizdarmwn/notwoe.Version=$(VERSION)

build:
	go build -ldflags "$(LDFLAGS)" -o notwoe ./cmd/notwoe

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

cross:
	GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-windows-amd64.exe ./cmd/notwoe
	GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o notwoe-darwin-arm64 ./cmd/notwoe
	GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-darwin-amd64 ./cmd/notwoe
	GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o notwoe-linux-amd64 ./cmd/notwoe
	GOOS=linux GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o notwoe-linux-arm64 ./cmd/notwoe

gui-dev:
	cd cmd/notwoe-gui && go tool mygo dev

gui-build:
	cd cmd/notwoe-gui && go tool mygo build

gui-appimage:
	sh cmd/notwoe-gui/scripts/make-appimage.sh

gui-windows-portable:
	cd cmd/notwoe-gui && go tool mygo build -platform windows/amd64 && v=$$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' mygo.json | head -n1) && cp build/windows-amd64/notwoe.exe build/windows-amd64/notwoe-$$v-windows-amd64-portable.exe && ls -lh build/windows-amd64/notwoe-$$v-windows-amd64-portable.exe

clean:
	rm -f notwoe notwoe-*.exe notwoe-windows-* notwoe-darwin-* notwoe-linux-*
	rm -rf cmd/notwoe-gui/build cmd/notwoe-gui/.mygo

.PHONY: build test vet fmt cross gui-dev gui-build gui-appimage gui-windows-portable clean
