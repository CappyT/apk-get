.PHONY: build test live-test proto clean

build:
	mkdir -p bin
	go build -o bin/apk-get ./cmd/apk-get
	go build -o bin/apk-get-mcp ./cmd/apk-get-mcp

test:
	go test ./...

live-test:
	APK_GET_LIVE=1 go test ./internal/play -run TestLivePlay -v -count=1

proto:
	./scripts/gen-proto.sh

clean:
	rm -rf bin
