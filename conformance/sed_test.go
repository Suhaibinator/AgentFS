//go:build darwin || linux

package conformance

import (
	"math/rand"
	"runtime"
	"strconv"
	"testing"
)

func TestUnixSed(t *testing.T) {
	scripts := []string{
		"sed -e", "sed -Y p a.txt", "sed '' a.txt", "sed -e '' a.txt",
		"sed 's/a/A' a.txt", "sed '[p' a.txt", "sed '1,' a.txt", "sed ',2p' a.txt",
		"sed -n '2,1p' a.txt",
		"sed -n '1p;$p' a.txt b.txt", "sed -n '1,$p' empty b.txt empty",
		"sed 's/gamma/GAMMA/' b.txt", "sed -n 'p;p' a.txt", "sed -n 'p' a.txt b.txt a.txt",
		"sed -n 'p' missing b.txt", "sed 's/a/b/' a.txt missing b.txt",
		"sed -n '1p;$p' < b.txt",
		"sed -n '/^alpha$/p' a.txt", "sed -n '/alpha/,/alpha/p' a.txt b.txt",
		"sed -n '/alpha/,/beta/p' a.txt b.txt", "sed -n '1,2p;2,3p' a.txt",
		"sed '1d;s/a/A/g' a.txt", "sed '/beta/d;s/alpha/A/' a.txt b.txt",
		"sed -n 's/alpha/ALPHA/p' a.txt", "sed -n 's/alpha/&&/p' a.txt",
		"sed -e 's/a/A/' -e 's/A/B/' a.txt", "sed -ne's/alpha/X/p' a.txt",
		"sed -E 's/(al)(pha)/\\2-\\1/' a.txt", "sed 's/\\(al\\)\\(pha\\)/\\2-\\1/' a.txt",
		"sed 's/alpha/\\1/' a.txt", "sed 's/alpha/\\&/' a.txt", "sed 's/alpha/\\\\/' a.txt",
		"sed 's!alpha!a\\!b!' a.txt", "sed 's/alpha/a\\/b/' a.txt",
		"sed 's|alpha|a\\;b|' a.txt", "sed 's/alpha/\\t/' a.txt",
		"sed 's/alpha/\\n/' a.txt",
		"sed 's/a/A/gg' a.txt",
		"sed 's/a/A/0' a.txt",
		"sed 's/a/A/2' a.txt", "sed -n 's/a/A/2p' a.txt",
		"sed 's/^/X/g;s/$/X/g' b.txt", "sed 's/a*/X/g' a.txt",
		"sed 's/a\\{0,2\\}/X/g' a.txt", "sed -E 's/(a|al)/X/g' a.txt",
		"sed -n '/alpha/ s//changed/p' a.txt", "sed 's/a/A/;s//a/' a.txt",
		"sed 's//A/' a.txt",
		"sed -n '1p\n3p' a.txt",
	}
	for _, script := range scripts {
		compare(t, script)
	}
}

func TestUnixSedDialect(t *testing.T) {
	t.Run("invalid_occurrence", func(t *testing.T) {
		for _, flag := range []string{"0", "2g3", "1 2", "9999999999999999999999"} {
			requireUnchangedFailure(t, "sed -i 's/a/A/"+flag+"' a.txt")
		}
	})
	t.Run("repeated_print_flag", func(t *testing.T) {
		// A repeated p is idempotent in AgentFS and BSD sed. GNU sed
		// rejects it, so use its equivalent single-print expression.
		compareWith(t, "sed 's/a/A/pp' a.txt", "sed 's/a/A/p' a.txt", nil)
	})
	t.Run("nul_record_option", func(t *testing.T) {
		// GNU sed implements NUL-delimited records. AgentFS does not expose
		// that option; exercise its own unsupported-option contract.
		requireUnchangedFailure(t, "sed -z p a.txt")
	})
}

func TestUnixSedSweep(t *testing.T) {
	random := rand.New(rand.NewSource(72423))
	addresses := []string{"", "1", "2", "$", "/alpha/", "/a$/", "1,2", "2,1", "1,$", "/alpha/,/beta/", "/alpha/,2"}
	operations := []string{"p", "d", "s/a/A/", "s/a/A/g", "s/a/A/p", "s/^/x/g", "s/a*/x/g", "s/alpha/<&>/p", "s/a\\/b/X/g", "s/l\\{1,2\\}/L/"}
	// Explicit test cases exercise incomplete final lines. Keep this
	// generated matrix terminated so repeated printing has the same
	// semantics across sed implementations.
	inputs := []string{"a.txt", "dir/a.txt", "empty", "a.txt dir/a.txt", "dir/a.txt a.txt", "empty a.txt empty", "< dir/a.txt"}
	for i := range 112 {
		command := "sed"
		if random.Intn(2) == 0 {
			command += " -n"
		}
		command += " '" + addresses[random.Intn(len(addresses))] + operations[random.Intn(len(operations))]
		if random.Intn(2) == 0 {
			command += ";" + addresses[random.Intn(len(addresses))] + operations[random.Intn(len(operations))]
		}
		command += "' " + inputs[random.Intn(len(inputs))]
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			compare(t, command)
		})
	}
}

// BSD sed requires an explicit empty backup extension for an in-place edit.
func TestUnixSedInPlace(t *testing.T) {
	for _, suffix := range []string{
		"'s/alpha/ALPHA/' a.txt",
		"'s/gamma/GAMMA/' b.txt",
		"-n '2p' a.txt",
		"'s/a/A/' a.txt dir/a.txt",
		"'s/a/A/' a.txt a.txt",
		"'s/a/A/' missing",
		"'s/a/A/' bin/exe",
		"'s/a/A/' 'two words'",
	} {
		virtual := "sed -i " + suffix
		unix := virtual
		if runtime.GOOS == "darwin" || runtime.GOOS == "freebsd" {
			unix = "sed -i '' " + suffix
		}
		compareWith(t, virtual, unix, nil)
	}
}
