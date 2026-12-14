# passy bar: one binary, the tray and the gateway.
#
# The bundle template lives in packaging/darwin, not build/darwin: this repository gitignores
# build/, so a plist placed there would never be committed and a fresh clone would build an
# app with no Info.plist.
#
# No cross-compiling: the Keychain bindings and the status item are cgo against macOS
# frameworks, and the spec ships a .app, not a portable blob.

APP     := build/PassyBar.app
BIN     := $(APP)/Contents/MacOS/passybar
VERSION ?= 0.1.0
GOFLAGS := -trimpath
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build app run test vet fmt tidy clean

all: app

build:
	@mkdir -p bin
	CGO_ENABLED=1 go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o bin/passybar ./cmd/passybar

app: build
	@rm -rf $(APP)
	@mkdir -p $(APP)/Contents/MacOS
	@cp bin/passybar $(BIN)
	@sed 's/@VERSION@/$(VERSION)/g' packaging/darwin/Info.plist > $(APP)/Contents/Info.plist
	@printf 'APPL????' > $(APP)/Contents/PkgInfo
	@codesign --force --sign - $(APP) 2>/dev/null || echo "note: ad-hoc signing skipped"
	@echo "built $(APP)"

run: app
	@pkill -f 'PassyBar.app/Contents/MacOS/passybar' 2>/dev/null || true
	@sleep 0.3
	@open $(APP)

# Explicit paths, not ./...: this repository also contains a Go file under node_modules,
# and the gateway is only these two trees.
PKGS := ./cmd/... ./internal/...

test:
	go test $(PKGS)

vet:
	go vet $(PKGS)

fmt:
	gofmt -l -w cmd internal

tidy:
	go mod tidy

clean:
	rm -rf bin $(APP)
