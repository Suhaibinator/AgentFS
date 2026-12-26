//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestGofmt(t *testing.T) {
	for _, script := range []string{
		`printf 'x:=[]int{1,2,3}\n' | gofmt`,
		`printf 'func f(){ println(1) }\n' | gofmt -d`,
		`printf 'package main; func main(){}\n' | gofmt -l`,
		`printf 'import("z";"a")' | gofmt`,
		`printf '\n\t\tif a{\nx++\n}\n\n' | gofmt`,
		`printf '  // example\nvar x=1\n' | gofmt`,
		`printf 'func invalid(' | gofmt`,
		`printf 'package p\nvar =\n' | gofmt`,
		"gofmt -w <empty",
		"gofmt ''",
		"gofmt -l -w .; gofmt -l .; cat dir/code.go",
		"gofmt -w dir/code.go; gofmt -d dir",
		"gofmt -l -d -w dir/code.go",
		"gofmt -d ./dir/code.go",
		"gofmt -- src",
		"gofmt missing a.txt",
		"gofmt -w a.txt dir/code.go",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{
				script: script, exactStatus: true, linuxMatrix: runtime.GOOS == "linux",
				files: []extraFile{
					{name: "dir/code.go", data: "package p\nimport (\n\"strings\"\n\"fmt\"\n)\nfunc f(){fmt.Println(strings.TrimSpace(\" hi \"))}", mode: 0755},
					{name: "dir/nested/ok.go", data: "package p\n"},
					{name: "dir/.ignored.go", data: "ignored"},
					{name: "src", data: "package p;var X = 0XFE\n"},
				},
			})
		})
	}
}
