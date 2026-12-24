PLUGIN_ID := cpa-qwenwork
VERSION ?= 0.1.0
LOCAL_GOOS := $(shell go env GOOS)

ifeq ($(LOCAL_GOOS),windows)
EXT := dll
else ifeq ($(LOCAL_GOOS),darwin)
EXT := dylib
else
EXT := so
endif

LDFLAGS := -s -w -X github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/cpa.Version=$(VERSION)

.PHONY: test build vet clean

test:
	go vet ./...
	go test ./...

build:
	CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "$(LDFLAGS)" -o bin/$(PLUGIN_ID).$(EXT) ./cmd/qwenwork-plugin

vet:
	go vet ./...

clean:
	rm -rf bin