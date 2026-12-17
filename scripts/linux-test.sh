#!/bin/sh
# Check formatting, vet, build and test inside the pinned Linux reference
# image (.github/linux-reference). The checkout is mounted read-only and the
# container has no network access.
#
# Usage: scripts/linux-test.sh [go test arguments]
# The default arguments are -race -count=1 ./...
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
image=agentfs-linux-reference
docker build --quiet --tag "$image" --file "$root/.github/linux-reference/Dockerfile" "$root" >/dev/null
if [ "$#" -eq 0 ]; then
	set -- -race -count=1 ./...
fi
exec docker run --rm --network=none --memory="${AGENTFS_LINUX_TEST_MEMORY:-3g}" \
	--volume "$root:/src:ro" --workdir /src "$image" sh -euc '
		head --version | head -n 1
		sed --version | head -n 1
		grep --version | head -n 1
		bash --version | head -n 1
		rg --version
		rg --pcre2-version
		tree --version
		git --version
		unformatted=$(gofmt -l .)
		if [ -n "$unformatted" ]; then
			printf "gofmt needed:\n%s\n" "$unformatted"
			exit 1
		fi
		go vet ./...
		go build ./...
		go test "$@"
	' sh "$@"
