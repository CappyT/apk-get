#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
PROTOC="${PROTOC:-protoc}"
export PATH="$(go env GOPATH)/bin:$PATH"
opts=()
for f in $(find protos -name '*.proto' | sort); do
  rel="${f#protos/}"
  dir="$(dirname "$rel")"
  case "$dir" in
    v1) pkg="github.com/CappyT/apk-get/internal/play/pb/v1" ;;
    v2) pkg="github.com/CappyT/apk-get/internal/play/pb/v2" ;;
    *) echo "unexpected proto dir: $dir" >&2; exit 1 ;;
  esac
  opts+=("--go_opt=M${rel}=${pkg}")
done
"$PROTOC" -Iprotos --go_out=internal/play/pb --go_opt=paths=source_relative "${opts[@]}" $(find protos -name '*.proto' | sort)
