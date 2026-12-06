//go:build darwin || linux

package conformance

import (
	"os/signal"
	"syscall"
	"testing"
)

// Pipeline stages run together, as in a Unix shell: a reader that has what
// it wants ends its writers, which a shell reports as status 141 (SIGPIPE),
// and no writer has to finish first. Every writer that is to be ended writes
// far more than the pipes and buffers on its way hold, so the reference does
// not depend on timing. Where the reader takes everything, the input is
// several pipes full and no more: grep, tail and sed read all of it, three
// times a case, within the oracle's deadline under the race detector.
func TestStreamingPipelines(t *testing.T) {
	if signal.Ignored(syscall.SIGPIPE) {
		t.Skip("this process ignores SIGPIPE, and so would the reference shell's children")
	}
	for _, script := range []string{
		// A reader that stops early.
		`seq 1 1000000 | head -n 1`,
		`seq 1 1000000 | head -n 1; echo $?`,
		`seq 1 1000000 | head -n 3 | tail -n 1; echo $?`,
		`seq 1 50000 | grep 7 | head -n 2`,
		`seq 1 1000000 | true; echo $?`,
		`x=$(seq 1 1000000 | head -n 1); echo "$x $?"`,
		`while :; do echo y; done | head -n 3; echo $?`,
		`while :; do printf 'y\n'; done | head -n 3`,
		`gen() { seq 1 "$1"; }; gen 1000000 | head -n 2`,
		`while :; do echo y; done | while read line; do echo "$line"; break; done; echo $?`,
		`while echo y | cat; do true | true; done | head -n 1`,
		`{ while :; do echo y; done | cat; } | head -n 1`,
		`{ { while :; do echo y; done | cat; } | cat; } | { cat | head -n 1; }`,
		`while :; do echo "$(echo y | cat)"; done | cat | head -n 1`,

		// The writer's status, which pipefail shows.
		`set -o pipefail; seq 1 1000000 | head -n 1; echo $?`,
		`set -o pipefail; seq 1 1000000 | true; echo $?`,
		`set -o pipefail; seq 1 1000000 | cat | head -n 2; echo $?`,
		`set -o pipefail; seq 1 1000000 | head -n 2 | cat; echo $?`,
		`set -o pipefail; while :; do echo y; done | head -n 3; echo $?`,
		`set -o pipefail; while :; do printf 'y\n'; done | head -n 3; echo $?`,
		`set -o pipefail; x=$(seq 1 1000000 | head -n 1); echo "$x $?"`,
		`set -o pipefail; seq 1 1000000 | { read first; echo "$first"; }; echo $?`,
		`set -o pipefail; seq 1 1000000 | { head -n 1 | cat; }; echo $?`,
		`set -o pipefail; { seq 1 1000000 | cat; } | head -n 1; echo $?`,
		`set -o pipefail; seq 1 1000000 | head -n 1 && echo yes || echo no`,
		`set -o pipefail; if seq 1 1000000 | head -n 1; then echo yes; else echo "no $?"; fi`,
		`set -e -o pipefail; seq 1 1000000 | head -n 1; echo not reached`,
		`set -e; seq 1 1000000 | head -n 1; echo reached`,
		`set -o pipefail; seq 1 1000000 | nosuch-command; echo $?`,
		`set -o pipefail; seq 1 1000000 | { exit 5; }; echo $?`,
		`seq 1 1000000 | false; echo $?`,

		// A utility that the signal ends leaves its stage running. A
		// builtin is the stage's own shell, which ends.
		`{ seq 1 1000000; echo $? > status; } | head -n 1; cat status`,
		`{ seq 1 1000000; seq 1 1000000; echo $? > status; } | head -n 1; cat status`,
		`{ seq 1 1000000; echo more; echo after > reached; } | head -n 1; test -e reached; echo $?`,
		`{ while :; do echo y; done; echo after > reached; } | head -n 1; test -e reached; echo $?`,
		`{ seq 1 1000000; printf 'more\n'; echo after > reached; } | head -n 1; test -e reached; echo $?`,
		`set -o pipefail; { seq 1 1000000; exit 3; } | head -n 1; echo $?`,
		`set -o pipefail; { seq 1 1000000; true; } | head -n 1; echo $?`,
		`set -e; { seq 1 1000000; echo after > reached; } | head -n 1; test -e reached || echo ended`,
		`f() { seq 1 1000000; echo $? > status; }; f | head -n 1; cat status`,
		`{ seq 1 1000000 || echo failed > reached; } | head -n 1; cat reached`,
		`{ cat missing; seq 1 1000000; echo $? > status; } 2>&1 | head -n 1 > /dev/null; cat status`,

		// The signal ends the command that wrote, not one that ran it or
		// one that wrote nothing.
		`echo 'seq 1 1000000; echo "inside $?" > inside' > lib.sh; { . ./lib.sh; echo "outside $?" > outside; } | head -n 1; cat inside outside`,
		`echo 'seq 1 1000000; echo more' > lib.sh; { . ./lib.sh; echo after > reached; } | head -n 1; test -e reached; echo $?`,
		// GNU find reports the signal that ended cat, and BSD find does not.
		`{ seq 1 1000000; find . -name a.txt -exec cat {} \; 2>/dev/null; echo $? > status; } | head -n 1; cat status`,
		`{ seq 1 1000000; printf '%s' ''; echo $? > status; } | head -n 1; cat status`,
		`set -o pipefail; { seq 1 1000000; printf ''; } | head -n 1; echo $?`,

		// A reader that wants everything gets it, whatever the size.
		`seq 1 99999 | tail -n 1`,
		`seq 1 50000 | grep -c 7`,
		`seq 1 100000 | cat | cat | sed -n 90000p`,
		`{ seq 1 50000; seq 1 50000; } | tail -n 2`,
		`seq 1 50000 | { read first; read second; echo "$first $second"; tail -n 1; }`,
		`seq 1 50000 | { tail -n 1; echo "status $?"; }`,
		`seq 1 50000 | { cat | tail -n 1; }; echo $?`,
		`for i in 1 2 3; do seq 1 30000 | tail -n 1; done | sort -u`,
		`seq 1 20000 > numbers; cat numbers | tail -n 1; cat < numbers | sed -n 3p; rm numbers`,

		// Stages stay subshells while they take turns.
		`x=outer; seq 1 50000 | { x=reader; cd dir; tail -n 1; echo "$x"; pwd; }; echo "$x"; pwd`,
		`x=outer; { x=writer; cd dir; seq 1 50000; echo "$x" > ../writer; } | { x=reader; tail -n 1; echo "$x"; }; echo "$x"; cat writer`,
		`f() { echo outer; }; { f() { seq 1 50000; }; f; } | { f() { tail -n 1; }; f; }; f`,
		`set -e; seq 1 50000 | { set +e; false; tail -n 1; }; false; echo not reached`,
		`seq 1 50000 | { n=$(tail -n 1); echo "last $n"; }`,
	} {
		t.Run(script, func(t *testing.T) {
			for _, bash := range []bool{false, true} {
				runOracle(t, oracleCase{script: script, exactStatus: true, bash: bash})
			}
		})
	}
}
