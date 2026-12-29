#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
export GOCACHE="$PWD/build/go-cache"
export CLANG_MODULE_CACHE_PATH="$PWD/build/clang-cache"
go test -C core -race -count=1 ./...
go vet -C core ./...
swift test --package-path macos --disable-sandbox --scratch-path build/swift --cache-path build/spm-cache --config-path build/spm-config --security-path build/spm-security
swiftc -typecheck -module-cache-path "$PWD/build/clang-cache" macos/NetworkExtension/FilterDataProvider.swift
go build -C core -o ../build/agentproxy-dev ./cmd/agentproxy-dev
build/agentproxy-dev diagnose-guard
AGENTPROXY_CI_CLI="$PWD/build/agentproxy-dev" python3 scripts/integration.py
