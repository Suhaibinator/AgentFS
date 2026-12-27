package conformance

import (
	"testing"

	"github.com/Suhaibinator/AgentFS/shell"
)

// Every built-in command must have a Linux comparison. A real recursive
// search first populates the cache in cold and evicted runs. Each script
// then sees the same private tree as the native shell.
func TestLinuxCacheCommands(t *testing.T) {
	scripts := map[string]string{
		"pwd":      "pwd; cd dir; pwd",
		"cd":       "cd dir; cat a.txt; cd ..; pwd",
		"ls":       "ls -1a; ls -d dir a.txt",
		"tree":     "tree -a -L 2",
		"find":     "set -o pipefail; find . -type f -name '*.txt' | sort",
		"cat":      "cat a.txt b.txt",
		"head":     "head -n 2 a.txt",
		"tail":     "tail -n 2 b.txt",
		"xargs":    "printf 'two words\\000a.txt\\000' | xargs -0 -n1 cat",
		"nl":       "nl -ba -w3 -s: a.txt b.txt",
		"cut":      "grep -n alpha a.txt | cut -d: -f1",
		"diff":     "diff -u -L old -L new a.txt dir/a.txt",
		"grep":     "set -o pipefail; grep -rn alpha . | sort",
		"rg":       "rg --sort path -n alpha .",
		"wc":       "wc -l <a.txt",
		"sort":     "sort -ru a.txt",
		"uniq":     "sort a.txt | uniq -c",
		"seq":      "seq -w 8 11",
		"echo":     "echo alpha; echo -n beta",
		"true":     "true && echo success",
		"false":    "false",
		"test":     "test -f a.txt && test -d dir",
		"[":        "[ -s b.txt ] && [ ! -e missing ]",
		"printf":   "printf '%s %03d\\n' alpha 7",
		"read":     "read -r line <a.txt; echo \"$line\"",
		"local":    "f() { local x=inner; echo \"$x\"; }; x=outer; f; echo \"$x\"",
		"mkdir":    "mkdir -p x/y; echo saved >x/y/z; cat x/y/z",
		"touch":    "touch created; touch -c missing; ls -1",
		"tee":      "cat a.txt | tee copy dir/copy | wc -l; echo end | tee -a copy; cat copy",
		"rm":       "rm -r dir; rm a.txt; ls -1",
		"cp":       "cp -r dir copy; cat copy/a.txt",
		"mv":       "mv a.txt moved; mv moved dir/moved; cat dir/moved",
		"gofmt":    "echo 'package p;var x=1' >file.go; gofmt -l -w file.go; cat file.go",
		"sed":      "sed -i 's/alpha/new/g' a.txt; rg -n new a.txt",
		"git":      "git show HEAD:a.txt; echo new >a.txt; git add a.txt; git status --short",
		"exit":     "echo done >saved; exit 7",
		"set":      "set -o pipefail; false | true",
		"export":   "export x=alpha; echo \"$x\"",
		":":        ": >file; cat file",
		"break":    "for x in a b; do echo \"$x\"; break; done",
		"continue": "for x in a b; do [ \"$x\" = a ] && continue; echo \"$x\"; done",
		"return":   "f() { return 3; }; f",
		".":        "echo 'x=dotted' >script; . ./script; echo \"$x\"",
		"source":   "echo 'x=sourced' >script; source ./script; echo \"$x\"",
		"timeout":  "timeout 2 cat a.txt",
		// Help text describes the installed shell's programs.
		"help": "help test >/dev/null",
		// apply_patch is an extension without a Debian executable. Use
		// an independent native edit to check the exact resulting bytes.
		"apply_patch": "apply_patch <<'PATCH'\n*** Begin Patch\n*** Add File: added\n+alpha\n*** End Patch\nPATCH\ncat added",
	}
	commands := shell.New().Commands
	for name := range commands {
		if scripts[name] == "" {
			t.Errorf("missing Linux script for %q", name)
		}
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			if commands[name] == nil {
				t.Fatalf("unregistered command %q", name)
			}
			c := oracleCase{linuxMatrix: true, prime: true, linuxGit: name == "git", script: script}
			if name == "apply_patch" {
				c.reference = "printf 'alpha\\n' >added; cat added"
			}
			runOracle(t, c)
		})
	}
}

func TestLinuxCacheReadDenied(t *testing.T) {
	for _, script := range []string{
		"cat a.txt", "cat <a.txt", "rg alpha a.txt", "grep alpha a.txt",
		"rg -n beta a.txt b.txt", "grep -n beta a.txt b.txt",
		"set -o pipefail; rg alpha . | sort",
		"set -o pipefail; grep -r alpha . | sort",
		"rg --no-messages absent .", "grep -rs absent .",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, denied: "a.txt", script: script})
		})
	}
}

// Unlike ripgrep, Git keeps the first endpoint of a reversed range and
// continues matching the other members of the class without a diagnostic.
func TestLinuxCacheGitIgnore(t *testing.T) {
	for _, script := range []string{
		"printf '[z-a].txt\\n*.log\\n' >.gitignore; touch new.txt z.txt y.txt omit.log; git status --short; git add -A; git status --short",
		"echo '[0-2z-ac].out' >.gitignore; touch 1.out z.out a.out c.out; git status --short; git add -A; git status --short",
		"echo '[!z-a].out' >.gitignore; touch z.out a.out y.out; git status --short; git add -A; git status --short",
		"echo '[!]].out' >.gitignore; touch '].out' z.out; git add -A; git status --short",
		"echo '[[:digit:]-z].out' >.gitignore; touch -- -.out 7.out k.out z.out; git add -A; git status --short",
		"echo '[![:digit:]-z].out' >.gitignore; touch -- -.out 7.out k.out z.out; git add -A; git status --short",
		"echo '[[:digit:]-a-c].out' >.gitignore; touch -- -.out 7.out b.out z.out; git add -A; git status --short",
		"echo '[a-[:digit:]].out' >.gitignore; touch -- -.out 7.out a.out z.out; git add -A; git status --short",
		"echo '[\\]].out' >.gitignore; touch '].out' z.out; git add -A; git status --short",
		"echo '[a\\-z].out' >.gitignore; touch -- -.out a.out b.out z.out; git add -A; git status --short",
		"echo '[a.out' >.gitignore; touch '[a.out' a.out; git add -A; git status --short",
		"echo '[[=a=]].out' >.gitignore; touch 'a].out' a.out; git add -A; git status --short",
		"echo 'one\\  ' >.gitignore; echo 'two\\\\  ' >>.gitignore; echo 'three\\\\\\  ' >>.gitignore; touch one 'one ' 'two\\' 'two\\ ' 'three\\' 'three\\ '; git add -A; git status --short",
		"echo 'tail\\' >.gitignore; touch tail 'tail\\'; git add -A; git status --short",
		"echo 'dir/***/hit' >.gitignore; mkdir -p dir/a/b; touch dir/hit dir/a/hit dir/a/b/hit dir/miss; git add -A; git status --short",
		"echo 'dir/**\\/hit' >.gitignore; mkdir -p dir/a/b; touch dir/hit dir/a/hit dir/a/b/hit; git add -A; git status --short",
		"echo 'dir/sub**/hit' >.gitignore; mkdir -p dir/sub/a; touch dir/subhit dir/sub/hit dir/sub/a/hit; git add -A; git status --short",
		"echo 'd?r/sub**/hit' >.gitignore; mkdir -p dir/sub/a; touch dir/subhit dir/sub/hit dir/sub/a/hit; git add -A; git status --short",
		`echo '\#**/*.txt' >.gitignore; mkdir -p '#src/sub'; touch '#notes.txt' '#src/x.txt' '#src/sub/x.txt'; git add -A; git status --short`,
		`echo '\!**/*.txt' >.gitignore; mkdir -p '!src/sub'; touch '!notes.txt' '!src/x.txt' '!src/sub/x.txt'; git add -A; git status --short`,
		`echo '/#**/*.txt' >.gitignore; mkdir -p '#src/sub'; touch '#notes.txt' '#src/x.txt' '#src/sub/x.txt'; git add -A; git status --short`,
		"printf 'dir[!x]one\\ndir[.-0]two\\ndir[[:punct:]]three\\ndir[/]four\\n' >.gitignore; touch dir/one dir/two dir/three dir/four dir.one dir0two dir.three; git add -A; git status --short",
		"printf '?.out\\n??.tmp\\né.log\\n' >.gitignore; touch é.out x.out é.tmp x.tmp é.log; git status --short; git add -A; git status --short",
		"mkdir é; echo '[!x].out' >é/.gitignore; touch é/é.out é/y.out é/x.out; git add -A; git status --short",
		"echo '[é].out' >.gitignore; touch é.out; git add -A; git status --short",
		"echo 'out/**' >.gitignore; mkdir out; echo alpha >'out/one\ntwo'; git add -A; git status --short",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, linuxGit: true, script: script})
		})
	}
}
