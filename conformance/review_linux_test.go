package conformance

import "testing"

// Exercise a review across separate tool calls. Each one reopens the
// previous workspace snapshot. Include a deletion and an untouched,
// unformatted file to catch edits to paths outside the selected set.
func TestLinuxCacheReviewAndEdit(t *testing.T) {
	runOracle(t, oracleCase{
		linuxMatrix: true, linuxGit: true,
		files: []extraFile{
			{name: "two words.go", data: "package p\n\nfunc OldName() {}\n", mode: 0755},
			{name: "dir/call.go", data: "package p;func call(){OldName()}\n"},
			{name: "-extra.go", data: "package p;var f=OldName\n"},
			{name: "unchanged.go", data: "package p;var x=3\n"},
			{name: "deleted.go", data: "package p\n"},
		},
		calls: []string{
			`rg --sort path -n -tgo OldName . | cut -d: -f1,2 | tee review.txt`,
			`rg -0 -l -tgo OldName . | xargs -0 -r sed -i 's/OldName/NewName/g' --`,
			`rm deleted.go`,
			`set -o pipefail; git diff --name-only -z --diff-filter=M -- '*.go' | xargs -0 -r gofmt -d --; echo "$?"`,
			`set -o pipefail; git diff --name-only -z --diff-filter=M -- '*.go' | xargs -0 -r gofmt -w --`,
			`nl -ba -w2 -s' ' dir/call.go | sed -n '2,4p'`,
			`git show 'HEAD:two words.go' | diff -u -L before -L after - 'two words.go'`,
			`git diff -U0 -- '*.go'`,
			`git add -- '*.go' && git diff --quiet && git diff --cached --name-status`,
		},
	})
}
