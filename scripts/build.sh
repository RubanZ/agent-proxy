#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
export GOCACHE="$PWD/build/go-cache"
export CLANG_MODULE_CACHE_PATH="$PWD/build/clang-cache"
mkdir -p build artifacts
# Keychain adapter is compiled locally; no external Go or Swift dependencies.
CGO_ENABLED=1 go build -C core -trimpath -o ../build/agentproxy-dev ./cmd/agentproxy-dev
swift build --package-path macos -c release -Xswiftc -DAGENTPROXY_DEVELOPMENT --disable-sandbox --scratch-path build/swift --cache-path build/spm-cache --config-path build/spm-config --security-path build/spm-security
app="$PWD/artifacts/AgentProxy Dev.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources"
# Replace executable inodes atomically: existing UI/core sessions keep their code.
cp build/swift/release/AgentProxy "$app/Contents/MacOS/.AgentProxy.new"
mv -f "$app/Contents/MacOS/.AgentProxy.new" "$app/Contents/MacOS/AgentProxy"
cp build/agentproxy-dev "$app/Contents/Helpers/.agentproxy-dev.new"
mv -f "$app/Contents/Helpers/.agentproxy-dev.new" "$app/Contents/Helpers/agentproxy-dev"
cp macos/Info.plist "$app/Contents/Info.plist"
codesign --force --sign - --identifier dev.agentproxy.cli "$app/Contents/Helpers/agentproxy-dev"
codesign --force --sign - --identifier dev.agentproxy.macos "$app"
codesign --verify --deep --strict "$app"
/usr/bin/ditto -c -k --sequesterRsrc --keepParent "$app" "$PWD/artifacts/AgentProxy-Dev-macos-arm64.zip"
printf 'App: %s\n' "$app"
