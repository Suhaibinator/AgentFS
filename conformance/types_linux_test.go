package conformance

import "testing"

func TestLinuxCacheTypes(t *testing.T) {
	for _, script := range []string{
		"rg -tlocal --type-add 'local:*.agent' --sort path alpha",
		"rg --type-add='local:*.agent' --type=local --sort path alpha .",
		"rg --type-add 'go:*.agent' --sort path -tgo alpha",
		"rg --type=go --type-clear=go --type-add 'go:*.agent' --sort path alpha",
		"rg --type-add 'local:*.go' --type-clear local --type-add 'local:*.agent' --files --sort path -tlocal",
		"rg --type-clear absent --type-clear all --files --sort path -tgo",
		"rg --type-add 'local:include:go,txt' --type-clear go --sort path -tlocal alpha",
		"rg --type-add 'local:include:go' --type-add 'go:*.agent' --files --sort path -tlocal",
		"rg --type-add 'local:include:go,txt' -tlocal -Ttxt --files --sort path",
		"rg --type-add 'local:include:go,txt' -Ttxt -tlocal --files --sort path",
		"rg -tlocal -Ttxt -tlocal --type-add 'local:*.{go,txt}' --files --sort path",
		"rg -tlocal -Tlocal --type-add 'local:*.agent' --files --sort path",
		"rg --type-not local --type-add 'local:*.agent' --files --sort path",
		"rg -tall --type-add 'local:*.agent' --files --sort path",
		"rg -Tall --type-add 'local:*.agent' --files --sort path",
		"rg --type-add 'local:*.agent' -tall --files --sort path",
		"rg --type-add 'local:*.agent' -Tall --files --sort path",
		"rg --type-clear txt -tall --type-add 'txt:*.agent' --files --sort path",
		"rg -tall --type-clear txt --type-add 'txt:*.agent' --files --sort path",
		"rg -tall --type-add 'txt:*.agent' --files --sort path",
		"rg -tall -Tlocal -tgo --type-add 'local:include:go,txt' --files --sort path",
		"rg --type-add 'local:*.{go,agent}' --files --sort path -tlocal",
		"rg --type-add 'local:*.gen.go' --files --sort path -tlocal",
		"rg --type-add 'local:src.go' -tgo -Tlocal --files --sort path",
		"rg --type-add 'local:src.go' -Tgo -tlocal --files --sort path",
		"rg -tcpp -tmake --files --sort path",
		"rg --type-add 'local:dir/*.txt' --files --sort path -tlocal",
		"rg --type-add 'local:**/*.txt' --files --sort path -tlocal",
		"rg --type-add 'local:?.txt' --files --sort path -tlocal",
		"rg --type-add 'local:é.txt' --files --sort path -tlocal",
		"rg --type-add 'local:[!a].txt' --files --sort path -tlocal",
		"rg --type-add 'local:*' --files --sort path -tlocal",
		"rg --type-add 'local:*.agent' -tlocal --sort path alpha a.txt",
		"rg --type-add 'local:*.agent' -tlocal --files --sort path -g '*.go'",
		"rg --type-add 'local:*.agent' --files --sort path -tlocal; rg --files -tlocal",
		"rg --type-clear txt --files --sort path -tgo; rg --files --sort path -ttxt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "src.go", data: "alpha\n"},
				{name: "src.gen.go", data: "alpha\n"},
				{name: "src.GO", data: "alpha\n"},
				{name: "src.cpp", data: "alpha\n"},
				{name: "Makefile", data: "alpha\n"},
				{name: "dir/src.agent", data: "alpha\n"},
				{name: ".local.agent", data: "alpha\n"},
				{name: "é.txt", data: "alpha\n"},
				{name: "ignored.agent", data: "alpha\n"},
				{name: ".ignore", data: "ignored.agent\n"},
			}})
		})
	}
}

func TestLinuxCacheTypeListing(t *testing.T) {
	for _, script := range []string{
		"rg --type-list --type-clear txt --type-add 'go:*.agent'",
		"rg --type-add 'local:z' --type-add 'local:a' --type-add 'local:a' --type-list",
		"rg --type-add 'ß:*.go' --type-add '1:*.agent' --type-list",
		"rg --type-add 'local:include:go,txt' --type-add 'local:include:local' --type-list",
		"rg --type-add 'local:[' --type-list -tgo",
		"rg --type-add 'local:*.agent' --type-clear local --type-list",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheTypeErrors(t *testing.T) {
	for _, script := range []string{
		"rg --type-clear txt -ttxt alpha",
		"rg -tall --type-clear txt --files",
		"rg --type-add 'local:*.agent' -Tall --type-clear local --files",
		"rg -ttxt --type-clear txt --type-list",
		"rg --type-list -tunknown",
		"rg --type-add 'local:include:absent' --type-add 'absent:*.txt' --files",
		"rg --type-add 'local:include:go,local' --files",
		"rg --type-add 'local:include:go, txt' --files",
		"rg --type-add 'local:include:all' --files",
		"rg --type-add 'all:*.txt' --files",
		"rg --type-add 'local_name:*.txt' --files",
		"rg --type-add 'local:' --files",
		"rg --type-add 'local' --files",
		"rg --type-add 'local:foo:bar' --files",
		"rg --type-add 'local:[' -tlocal --type-list",
		"rg --type-add 'local:[z-a]' -tlocal --files",
		"rg --type-add 'local:{a' -tlocal --files",
		"rg --type-add 'local:\\' -tlocal --files",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
