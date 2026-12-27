package conformance

import "testing"

func TestLinuxCacheQuotedNestedAssignment(t *testing.T) {
	for _, script := range []string{
		`f() { IFS=:; local z; printf '<%s>' "${x:-${z:=set}:${z+$@}:b}"; echo; }; f c d; f 'a:b' '' c; f ''; f`,
		// A single empty argument survives a direct $@, but a nested
		// expansion returning only that argument is an empty scalar.
		`f() { IFS=:; local z; printf '<%s>' "${x:-${z:=set}:${z:+$@}}" "${x:-set:$@}"; echo; }; f; f ''; f '' ''; f a ''; f '' b`,
		// A quoted empty result also affects a later $@ in the same word.
		`f() { IFS=:; local u v; printf '<%s>' "p${x:-a:${u:-$@}:$@}s" "${x:-a:${v:=}:$@}" "${x:-a:${u:-$*}:$@}"; echo; }; f ''; f a ''; f '' ''`,
		// A top-level empty field still contributes an argument.
		`g() { echo "$#"; }; f() { IFS=:; g "$@${x:-:$@}"; }; f; f ''; f '' ''`,
		// An empty assignment selects + but skips :+ and -.
		`f() { IFS=:; local z; printf '<%s>' "p${x:-${z=}:${z+$@}:b}s" "${x:-a:${z:+$@}:b}" "${x:-a:${z-$@}:b}"; }; f c d; f`,
		// A selected $@ in an assignment can split a preceding colon
		// without contributing a trailing field when there are no arguments.
		`f() { IFS=:; local z u; printf '<%s>' "${x:-${z:=set}:${z:+${u:=$@}}}" "$u"; }; f; f ''; f c d`,
		// Both the prefix and the newly selected substitution run once.
		`f() { IFS=:; local z; printf '<%s>' "${x:-$(echo prefix >>log; echo a):${z:=set}:${z:+$(echo selected >>log; echo p)${u:-$@}}:b}" "$z"; }; f c d; cat log`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
