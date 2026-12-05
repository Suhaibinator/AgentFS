#!/bin/sh
# Regenerate the Go code for the session state schema. It needs protoc and
# protoc-gen-go v1.36.12 (go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12)
# on PATH. The generated code is committed, so building AgentFS needs neither.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
want=v1.36.12
have=$(protoc-gen-go --version | awk '{print $2}')
if [ "$have" != "$want" ]; then
	echo "protoc-gen-go $have found; want $want" >&2
	exit 1
fi
dir=$root/vfs/internal/statepb
protoc --proto_path="$dir" --go_out="$dir" --go_opt=paths=source_relative "$dir/state.proto"
