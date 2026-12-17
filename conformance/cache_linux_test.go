package conformance

import "testing"

// Single-file commands keep defined ordering. Where traversal order is
// unspecified, sort in both shells with pipefail enabled.
func TestLinuxCacheMatrix(t *testing.T) {
	for _, script := range []string{
		"set -o pipefail; rg -n alpha . | sort",
		"set -o pipefail; grep -rn alpha . | sort",
		"rg -q alpha .",
		"rg -v -n alpha a.txt",
		"rg -l --hidden hidden .",
		"rg -i 'ÉCOLE' utf8",
		"rg -n '^alpha' bom",
		"rg -a alpha binary",
		"rg alpha binary",
		"rg -F absent .",
		"grep -rq absent .",
		"printf 'first\\nlast\\n' | rg -n last",
		"grep -En '^a.+a$' < a.txt > hits; cat hits",
		"echo '*.txt' > .ignore; echo '!a.txt' > .rgignore; set -o pipefail; rg -l alpha . | sort",
		"mkdir .git; echo 'dir' > .gitignore; rg -l delta .",
		"rg -n -C1 beta a.txt b.txt",
		"grep -n -B1 -A1 beta a.txt b.txt",
		"rg -nHC1 hit context",
		"rg --after-context=1 -B1 --context-separator=gap -n hit context",
		"grep -n -C0 hit context",
		"rg -A1 -C2 -m1 hit context",
		"rg -n -A3 -m1 alpha a.txt",
		"grep -n -A3 -m1 alpha a.txt",
		"rg --max-count 1 -oc a a.txt",
		"rg -m0 alpha a.txt",
		"rg -C3 -o et a.txt",
		"rg -n -g '*.txt' -g '!dir/**' alpha .",
		"rg --files -g '*.txt' | sort",
		"rg --files --sort path",
		"rg -uu --files --sort path",
		"rg --files -g 'missing*'",
		"rg --files -g 'dir/**' --sort path",
		"rg --files --iglob 'A.TXT' --sort path",
		"rg --files -g '*.{txt,md}' --sort path",
		"rg --files -0 -t txt --sort path",
		"rg --files --type-not txt -d 1 --sort path",
		"rg --files --type notatype",
		"rg --files --max-depth=0 .",
		"rg --files -",
		"echo '*.txt' > .ignore; rg -g '*.txt' --sort path -l alpha",
		"echo '*.txt' > .ignore; rg --no-ignore-dot -t txt -n --sort path alpha",
		"echo '*.txt' > .gitignore; rg --no-require-git --files -t txt",
		"echo '*.txt' > .ignore; rg -n -g '!*.txt' alpha a.txt",
		"rg -j1 --sort path -g '*.txt' -g '!b.txt' -n0 alpha .",
		"rg -o 'al|alpha' a.txt",
		"rg -n '\\balpha\\b' a.txt",
		"rg -S 'école' utf8",
		"rg -i -S 'Alpha' a.txt",
		"rg -i -o '\\bécole\\b' utf8",
		"rg -o 'a\\B' a.txt",
		"rg -own alpha a.txt",
		"rg --count-matches a a.txt",
		"rg -co a a.txt",
		"rg -c --include-zero absent a.txt",
		"rg -Nn -e alpha -e gamma a.txt b.txt | sort",
		"rg --afs-unknown alpha",
		"grep --afs-unknown alpha",
		"rg alpha missing",
		"grep alpha missing",
		"set -o pipefail; rg -L alpha dir | sort",
		"rg --files --follow --sort path dir",
		"set -o pipefail; grep -R alpha dir | sort",
		"set -o pipefail; grep -r alpha dir | sort",
		"set -o pipefail; rg --no-follow alpha dir | sort",
		"cat dir/link", "cat < dir/link", "cat dir/dangling",
		"rg -n alpha dir/link", "rg alpha dir/dangling", "rg --files dir/link",
		"grep -rn alpha dir/link", "grep alpha dir/dangling",
		"echo private >a.txt; cat dir/link; rg -n private dir/link",
		"cat missing",
		"cat dir",
		"not_installed",
		"grep -q absent .",
		"echo ok\nnot_installed",
		"cat < missing",
		"echo text > dir",
		"ls missing",
		"rg -n delta dir; cat a.txt > saved; echo beta >> saved; grep -c beta saved",
		"echo new > a.txt; rm b.txt; echo new > fresh; set -o pipefail; rg -n new . | sort; ls -1",
		"rg -l delta dir; rm -r dir; mkdir dir; echo restored >dir/new; rg -n restored dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, links: true, files: []extraFile{
				{name: "context", data: "x\n1\n2\nhit\n4\n5\n6\n7\nhit\n9\n10\n"},
				{name: "utf8", data: "École\n"}, {name: "bom", data: "\ufeffalpha\n"}, {name: "binary", data: "alpha\x00beta\n"},
			}})
		})
	}
}

func TestLinuxCacheBetweenCalls(t *testing.T) {
	runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
		"rg -l gamma .; echo private >a.txt; rm b.txt; echo private >fresh",
		"cat <fresh; set -o pipefail; rg -n private . | sort; ls -1",
	}})
}
