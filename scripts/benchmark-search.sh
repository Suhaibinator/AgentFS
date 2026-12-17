#!/bin/sh
# Compare the pre-cache revision, this checkout and the installed native rg.
# Requires Linux, Go, git, rg and a local copy of the baseline commit.
set -eu
cd "$(dirname "$0")/.."
baseline=2eb6b15e5e715b31df0619d7bec45277519758e2
export AGENTFS_BENCH_RUNS="${AGENTFS_BENCH_RUNS:-30}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
git archive -o "$tmp/baseline.tar" "$baseline"
tar -xf "$tmp/baseline.tar" -C "$tmp"
cp scm/github/search_bench_linux_test.go "$tmp/scm/github/"
go version
rg --version
uname -srmp
echo "Baseline $baseline"
(cd "$tmp" && go test -buildvcs=false -count=1 -timeout 10m -v -run '^TestSearchBaseline$' ./scm/github)
echo "Checkout $(git rev-parse HEAD)"
go test -buildvcs=false -count=1 -timeout 10m -v -run '^TestSearch(Baseline|Disk)$' ./scm/github
