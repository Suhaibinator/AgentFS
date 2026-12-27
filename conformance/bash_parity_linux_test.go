package conformance

import "testing"

func TestLinuxCacheBashAssignments(t *testing.T) {
	for _, script := range []string{
		`v=old; v=new >"$v"; echo "$v"; ls -1`,
		`v=old; v=new >missing/out; echo "$v"`,
		`v=old; v=new echo "$v" >"$v"; echo "$v"; cat old`,
		`v=old; v=new true >missing/out; echo "$v"`,
		`export X=1 >missing/out; echo survived; echo "$X"`,
		`a=x b=$a c=$(echo "$b"); echo "$a/$b/$c"`,
		`f() { echo "<$a>/<$b>"; }; a=$b f "${b:=arg}"; echo "<$a>/<$b>"`,
		`f() { echo "<$a>/<$b>"; }; a=$b b=$a f "${b:=arg}"; echo "<$a>/<$b>"`,
		`f() { echo "$a/$b"; }; a=outer; a=tmp b=$(echo "$a") f; echo "$a/$b"`,
		`f() { echo "$a/$b/$c"; }; a=outer; a= b=${a:=chosen} c=$a f; echo "$a/$b/$c"`,
		`a=outer; a= b=${a:=chosen} a=last echo "$a" >"$a"; cat chosen; echo "$a"`,
		`a=outer; a= b=${a:=chosen} true >missing/out; echo "$a"`,
		`a=outer; a= b=$(echo "${a:=chosen}") true; echo "$a"`,
		`set -e; if v=$(false; echo yes); then echo "$v"; else echo wrong; fi`,
		`set -e; v=$(false; echo yes); echo "$v"`,
		`set -e; v=$(false); echo unreachable`,
		`set -e; echo "$(false; echo yes)"; echo done`,
		`set -e; v=$(set -e; false; echo unreachable); echo unreachable`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheBashConditionalSubstitution(t *testing.T) {
	for _, script := range []string{
		`if v=$(set -e; false; echo yes); then echo "$v"; else echo wrong; fi`,
		`set -e; v=$(set -e; false; echo yes) || echo wrong; echo "$v"; false; echo unreachable`,
		`f() { set -e; false; echo yes; }; v=$(f) && echo "$v"; v=$(f); echo "$?/$v"`,
		`if [[ $(set -e; false; echo yes) == yes ]]; then echo yes; else echo wrong; fi`,
		`if echo "$(set -e; false; echo hello)" >"$(echo out; set -e; false; echo wrong)"; then cat out; fi`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheBashFields(t *testing.T) {
	for _, script := range []string{
		`f() { IFS=:; a="$@"; b="$*"; c=$@; d=$*; echo "$a/$b/$c/$d"; }; f a b`,
		`f() { IFS=; a="$@"; b="$*"; c=$@; d=$*; echo "$a/$b/$c/$d"; }; f a b`,
		`f() { IFS=; a=$*; local b=$* c="$*"; export d=x$*y e="x$*y"; printf '<%s>' "$a" "$b" "$c" "$d" "$e"; }; f a '' b; f 'a b' c`,
		`f() { IFS=; local x; r=1; a=${q:-$*} b=${q:-"$*"} c="${q:-$*}" d=${r:+$*} e=${x:=$*}; printf '<%s>' "$a" "$b" "$c" "$d" "$e" "$x"; }; f a '' b; f '' ''`,
		`g() { printf '<%s>' "$a" "$b"; }; f() { IFS=; local x; a=${x:-$*} b=$* g; echo "${x:=${q:-$*}}/$x"; }; f a b; f '' ''`,
		`f() { IFS=:; local a="$@" b="$*"; echo "$a/$b"; }; f a b`,
		`f() { IFS=:; echo "${x:="$@"}"; echo "$x"; }; f a b`,
		`f() { IFS=:; printf '<%s>' ${x:=$@} "${y:=$@}" ${z:="$*"}; echo "/$x/$y/$z"; }; f a '' b`,
		`f() { IFS=; printf '<%s>' ${x:="$@"} ${y:=$*}; echo "/$x/$y"; }; f a b`,
		`printf '<%s>' ${x:="a b"} ${y:-"a b"} ${z:=""} done; echo "/$x/$y/$z"`,
		`printf '<%s>' ${x="*.txt"} "${y="*.txt"}"; echo "/$x/$y"`,
		`printf '<%s>' ${x:="$(echo seen >>log; echo 'a b')"} ${x:=$(echo skipped >>log)}; echo "/$x"; cat log`,
		`f() { echo "${#@}/${#*}/$#"; }; f; f x 'ab cd' '' yz`,
		`f() { IFS=:; printf '<%s>' ${x:-$@} ${x:-"$@"} ${x:-$*}; echo; }; f 'a:b' '' c; f '*.txt'; f`,
		`f() { IFS=:; printf '<%s>' ${x:-a:$@:b} pre${x:-a:$@:b}post ${x:-a:"$@":b}; }; f 'a:b' '' c; f`,
		`f() { IFS=':,'; v='1:2'; printf '<%s>' "${x:-a:$@:b}" pre"${v:+$v:$@:}"post "${x:-a,$@,*.txt}"; }; f 'a:b' '' c; f`,
		`f() { IFS=:; printf '<%s>' "${x:-a:$*:$@}" "${x:-a:$@:$*}"; echo; }; f ''; f '' ''; f a ''; f`,
		`f() { IFS=:; printf '<%s>' ${x:-a:${z:-$@}:b} "${x:-a:${z:-$@}:b}"; echo; }; f c d; f 'a:b' '' c; f; z=set; f c d`,
		`f() { IFS=:; printf '<%s>' "${x:-${w:-a}:${z+$@}:b}" "${x:-a:${z:+$@}:b}"; }; f a b; z=; f a b; z=yes; f a b`,
		`f() { IFS=:; local z; printf '<%s>' "${x:-$(echo once >>log; echo a):${z:=$@}:b}" "$z"; cat log; }; f c d`,
		`f() { IFS=:; printf '<%s>' ${x:-${z:-"$@"}:${u:-$@}}; }; f '' ''; f c d`,
		`f() { IFS=:; x=set; printf '<%s>' ${x:-$(echo skipped >>log):$@} ${x:+$(echo ran >>log; echo '1:2'):$@:${a:=present}}; echo "/$a"; cat log; }; f a b`,
		`f() { IFS=:; printf '<%s>' ${x:-f:$@:z*.txt}; }; touch 'f a z1.txt' 'f a z2.txt' 'f *.txt z1.txt' 'f name.txt z2.txt'; f a; f '*.txt'`,
		`f() { IFS=': '; x=y; printf '<%s>' ${x:+p$@q} ${z:-${y:-$@}}; echo; }; f 'a:b' '' c; f ' c ' d`,
		// A preceding empty quote absorbs the default's single empty field.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; local v=' ' u; g ""$v${x:-$v$@}; g "$u"$v${x:-$v$@}; g "x"$v${x:-$v$@}; }; f; f ''; f a b`,
		`f() { IFS=:; x=y; printf '<%s>' ${z-$@} ${x+$@} "${z:-$@}"; echo; }; f a '' b; f '' ''; f`,
		`g() { echo "$#"; printf '<%s>' "$@"; }; f() { IFS=:; g ${x:-$@}; }; f; f ''; f '' ''`,
		`g() { echo "$#"; printf '<%s>' "$@"; }; f() { local x; IFS=' :'; g $@; g $*; g ${x:=$@}; g $x; }; f ' :a' b; f ' : ' '  :b' c`,
		`g() { echo "$#"; printf '<%s>' "$@"; }; f() { local x; IFS=': '; g $@; g $*; g ""$@; g ${x:="$@"}; g $x; }; f ' :a' b; f ' : ' '  :b' c`,
		`f() { IFS=:; printf '<%s>' $@; echo; printf '<%s>' $*; echo; }; f 'a:' '' b; f a '' '' b; f 'a:' ':b'`,
		`f() { IFS=:; printf '<%s>' pre$@post; echo; printf '<%s>' pre$*post; echo; }; f '' '' '' ''; f 'x:' 'y:'; f x '' y`,
		`f() { IFS=': '; printf '<%s>' $*; echo; printf '<%s>' $@; echo; }; f '  a' ' ' bc; f 'a' '  ' ''; f 'a' ' :: b '`,
		`f() { IFS=' :'; v=' left:right:'; printf '<%s>' p${x:-"$@"$v}s p${x:-$v"$@"}s; }; f; f ''; f a b`,
		`f() { IFS=' :'; v=' :'; printf '<%s>' $v${x:-${y:-"$@"}${z:-$@}"$@"}a $v${x:-p$v"$@"}a $v${x:-"$@"$v}a; }; f`,
		`f() { IFS=' :'; printf '<%s>' p${x:-$(echo hit >>log; echo left:right:)"$@"}s; }; f; x=set; f; cat log`,
		`f() { IFS=''; printf '<%s>' $*; echo; printf '<%s>' $@; echo; }; f '  a' ' ' bc; f '' x '' y`,
		`f() { IFS=:; printf '<%s>' "$@"; echo; printf '<%s>' "$*"; echo; }; f a '' b; f; f '' ''`,
		`f() { printf '<%s>' ""$* ""$@ ""; echo; }; f '' '' b; f ' a' 'b '; f`,
		`f() { echo "$#"; printf '<%s>' "$@"; echo; }; v=' '; f ""$v; f ""$v""; f $v""$v; f $v`,
		`IFS=' :'; empty=; v='  a : : b  '; printf '<%s>' "$empty"$v"$empty" $v ""$v""`,
		`v=é; f() { echo "$l"; }; LC_ALL=C.UTF-8 l=${#v} f; echo "${#v}"`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			`v=é; echo "${#v}"`,
			`f() { IFS=é; printf '<%s>' "${x:-aé$@éb}" "${x:-$*$@}"; }; f 'céd' e`,
			`v=é中ár; printf '<%s>\n' "${v:1}" "${v:1:2}" "${v: -2:1}" "${v:0:-1}"`,
			`v=abc; echo "${v:9}.${v: -5:2}.${v:3}.${v:0:0}.${v:2:999}"`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: utf8, script: script})
			})
		}
	}
}

func TestLinuxCacheNestedQuotedArguments(t *testing.T) {
	for _, script := range []string{
		// Only an entirely empty quote can absorb a later empty scalar.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=':'; g "a$u"$v${x:-$@:}; g "$u$v"$v${x:-$@:}; g ${u:-""}$v${x:-$@:}; v=' '; g "${u:-}"$v${x:-$@:}; }; f; f ''`,
		// A standalone quote can contain several pieces. Adjacent
		// quotes inside the same default remain separate.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=:; g ${u:-"$a"}$v${x:-$@:}; g ${u:-"$1"}$v${x:-$@:}; g ${u:-"$a""$a"}$v${x:-$@:}; }; f; f ''; f hi`,
		// A second empty quote can leave a boundary for a suffix
		// without adding a final argument of its own.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=' '; g $v${x:-:""$@""}; g ${z:-$v${x:-:$@""}""}; g ${z:- ${x:-:$@""""}}; g ${x:-:$@""}; g ${x:-:$@""""}s; }; f`,
		// A single nested field can still protect a leading delimiter
		// from the whitespace before the outer default.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=' '; g $v${z:-:${x:- :$@a}}; g $@${z:-:${x:- :$@}}; g $v${z:-$1${x:- :$@}}; g $v${z:-:${x:- :$@}}; }; f; f ' '; f :`,
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=' '; g $v${z:-:${x:-$@a}}; g p${z:-${x:-$@a}:}s; g p${z:- ${x:-"$@"a} }s; }; f; f a; x=set; f a`,
		// An implicit end field can share the next positional boundary.
		// An explicit quote between them keeps its own empty argument.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=' '; g $v${z:-$*${x:-$@$2}""}$@; g $v${z:-:${x:-$@$u}""}$*; g $v${z:-:${x:-$@$u}""}"$@"; g $v${z:-:${x:-$@$u}""}""$@; }; f '' ''; f '' '' ''; f a ''`,
		// Keep the nested boundary for a suffix outside the braces, but
		// omit an implicit empty argument when nothing attaches to it.
		`g() { printf '<%s>' "$#" "$@"; echo; }; f() { IFS=': '; v=' '; g ${z:-$v${x:-:$@}""}; g ${z:-$v${x:-:$@}""}s; g $v${x:-:$@}""; g ${z:-$v${x:-:$@}}; g ${z:- ${x:-:$@}$@}; }; f ''; f '' ''; f a ''`,
		// Losing the boundary before a nested default shifts the output path.
		`echo keep >a; IFS=' :'; g() { printf '[%s]' "$@"; echo new >"$3"; }; f() { g x${x:- ${y:-:"$@"}} intended; }; f a`,
		// Whitespace outside the braces participates in the final split.
		`IFS=' :'; v=' '; f() { printf '<%s>' x$v${y:-:"$@"} x${x:-$v${y:-:"$@"}} x${x:-${y:-:"$@"}$v}z; }; f; f ''; f a; f a b`,
		`IFS=' :'; f() { printf '<%s>' x${x:- ${y:-a"$@"} }z; }; f; f a; f a b; y=set; f a b`,
		`IFS=' :'; f() { printf '<%s>' x${x:-$(echo once >>log; printf ' ')${y:+:"$@"}}z; }; f a; y=set; f a; x=set; f a; cat log`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheBashDirectories(t *testing.T) {
	for _, script := range []string{
		`CDPATH=dir cd sub; echo "$PWD/$OLDPWD"`,
		`CDPATH=missing:dir cd sub; pwd`,
		`CDPATH=dir cd emptydir; pwd`,
		`CDPATH=dir cd sub/..; pwd`,
		`HOME=dir CDPATH='~' cd sub; pwd`,
		`CDPATH='missing:~/sub/..'; HOME=dir; cd -P sub; pwd`,
		`mkdir sub; HOME=dir CDPATH='~' cd ./sub; pwd`,
		`HOME= CDPATH='~' cd -P dir; pwd`,
		`HOME= CDPATH='~' cd -P ''; pwd`,
		`CDPATH='~+' cd -P dir; pwd`,
		`PWD=dir CDPATH='~+/' cd -P sub; pwd`,
		`OLDPWD=dir CDPATH='~-' cd -P sub; pwd`,
		`cd dir; CDPATH='~-'; cd -P emptydir; pwd`,
		`f() { local PWD; CDPATH='~+' cd -P dir; pwd; }; f`,
		`CDPATH=dir cd -P sub; echo "$PWD/$OLDPWD"`,
		`CDPATH=missing:dir/ cd -LP sub/..; pwd`,
		`CDPATH=dir cd -P -L sub; pwd`,
		`CDPATH=. cd -P dir; pwd`,
		`CDPATH=dir cd ''; pwd`,
		`CDPATH=dir cd -P ''; pwd`,
		`CDPATH=:dir cd -P ''; pwd`,
		`mkdir sub; CDPATH=:dir cd sub; pwd`,
		`mkdir sub; CDPATH=dir: cd sub; pwd`,
		`mkdir sub; CDPATH=.:dir cd sub; pwd`,
		`mkdir sub; CDPATH=dir cd ./sub; pwd`,
		`mkdir sub; CDPATH=dir HOME=sub cd; pwd`,
		`mkdir dir/.hidden; CDPATH=dir cd .hidden; pwd`,
		`CDPATH=dir cd missing`, `CDPATH=dir cd a.txt`,
		`CDPATH=dir cd sub; cd -; echo "$PWD/$OLDPWD"`,
		`PWD=custom; echo "$PWD"; pwd; cd dir; echo "$PWD/$OLDPWD"`,
		`PWD=custom cd dir; echo "$PWD/$OLDPWD"; pwd`,
		`f() { cd dir; echo "$PWD/$OLDPWD"; }; PWD=custom f; echo "$PWD/$OLDPWD"; pwd`,
		`f() { local PWD=custom; cd dir; echo "$PWD/$OLDPWD"; }; f; echo "$PWD/$OLDPWD"; pwd`,
		`f() { local PWD; echo "<$PWD>/${PWD+set}"; cd dir; echo "$PWD/$OLDPWD"; }; f; echo "$PWD"; pwd`,
		`f() { local PWD; echo "$PWD"; cd dir; echo "$PWD/$OLDPWD"; }; PWD=prefix f; echo "$PWD"; pwd`,
		`f() { cd dir; local PWD; echo "$PWD/$OLDPWD"; }; PWD=prefix f; echo "$PWD"; pwd`,
		`g() { echo "${PWD-unset}"; cd dir; }; f() { local PWD; g; echo "$PWD/$OLDPWD"; }; f; echo "$PWD"; pwd`,
		`g() { local PWD=child; cd dir; }; f() { local PWD; g; echo "${PWD-unset}/$OLDPWD"; }; f; echo "$PWD"; pwd`,
		`OLDPWD=dir cd -; echo "$PWD/$OLDPWD"`,
		`OLDPWD= cd -; echo "$PWD/$OLDPWD"`,
		`cd -P ''; echo "$?/$PWD/$OLDPWD"`,
		`cd ''; echo "$PWD/$OLDPWD"`,
		`cd -`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
		`f() { local PWD; cd dir; }; f`,
		`echo "$PWD/$OLDPWD"; pwd; cd ..; echo "$PWD/$OLDPWD"`,
	}})
}

func TestLinuxCacheBashPatterns(t *testing.T) {
	for _, script := range []string{
		`touch 'x[1.txt'; printf '<%s>\n' x[*.txt`,
		`touch 'x[1.txt' 'x[!2.txt' 'x[[3.txt' 'x[]4.txt'; printf '<%s>\n' x[!*.txt x[[*.txt x[]*.txt`,
		`touch 'x[1.txt'; p='x[*.txt'; printf '<%s>\n' "$p" $p x\[*.txt x[[]*.txt`,
		`case 'x[a' in x[*) echo matched;; *) echo missed;; esac; [[ 'x[a' == x[* ]]`,
		`for p in '[[=a=]' '[[.a.]' '[[:alpha:]' '[[::]' '[[:a]'; do for x in '[a' '[=' '[:' '[.' 'a' '[' ':'; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
		`for p in '[a-[:alpha:]]' '[!a-[:digit:]]' '[a-[=z=]]'; do for x in 'a]' 'd]' '=]' 'z]' '[]' a z; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
		`touch 'x[a.txt' 'x[:.txt' 'xa].txt'; printf '<%s>\n' x[[=a=].txt x[[:alpha:].txt x[a-[:alpha:]].txt`,
		`for x in a b c ']' '[!a]'; do case "$x" in [![=a=]]) printf 'last <%s>' "$x";; esac; [[ $x == [![=a=]b] ]] && printf 'first <%s>' "$x"; done`,
		`touch xa.txt xb.txt; printf '<%s>\n' x[![=a=]].txt x[![.a.]].txt`,
		`case a in [[=a=]]) echo matched;; *) echo missed;; esac`,
		`case a in [[.a.]]) echo matched;; *) echo missed;; esac`,
		`case b in [a[=b=]]) echo matched;; *) echo missed;; esac`,
		`case x in [![.a.]]) echo matched;; *) echo missed;; esac`,
		`[[ a == [[=a=]] ]] && [[ b == [[.b.]] ]]`,
		`touch x!.txt x^.txt xy.txt; printf '<%s>\n' [[=a=]].txt x[[.y.]].txt x[[=!=]].txt x[[=^=]].txt`,
		`touch xz.txt xa.txt x7.txt; printf '<%s>\n' x[z-a7].txt x[!z-a7].txt x[!z-a].txt`,
		`for x in a h z -; do case $x in [[=a=]-[=z=]]) echo "equivalent $x";; esac; [[ $x == [[.a.]-[.z.]] ]] && echo "range $x"; done`,
		`for p in '[X[.ab.]-z]' '[[.ab.]-[.z.]]' '[[.ab.]-]' '[a-[.ab.]X]'; do for x in a z X -; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
		`for x in a 'a]' '[]'; do case $x in [[=ab=]]) echo "$x";; esac; done`,
		`for x in a _ 2 -; do [[ $x == [[:word:]] ]] && echo "$x"; [[ $x == [[:unknown:]a] ]] && echo "member $x"; done`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			`touch xé.txt x中.txt; printf '<%s>\n' x?.txt x??.txt x???.txt xé.*`,
			`touch xé.txt x中.txt; printf '<%s>\n' x*?.txt x*??.txt x*???.txt x*????.txt`,
			`case é in ?) echo one;; ??) echo two;; esac; [[ é == ? ]]; echo "$?"`,
			`case é in [[=é=]]) echo matched;; *) echo missed;; esac; [[ é == [[.é.]] ]]`,
			`for p in '[X[=[=]z]' '[X[=]=]z]' '[X[.[.]z]' '[X[=é=]z]'; do for x in X Xz] X=]z] z '[' ']' '=z]' é; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			`for p in '[X[=a=]]a]' '[X[=a=]]b]' '[X[=ab=]*.]' '[X[=[=]*.]' '[Xb-[=[=]]'; do for x in X X. X] Xa] Xb] a aa] b xb] '[' ']' z.; do [[ $x == $p ]] && printf '<%s:%s>' "$p" "$x"; done; done`,
			`touch 'Xz]' 'X' '=z]' 'z' 'é'; p='[X[=é=]z]'; printf '<%s>' $p`,
			`touch xé.txt xA.txt x界.txt x1.txt x_.txt; printf '<%s>\n' x[[:alpha:]].txt x[![:ascii:]].txt x[[:word:]].txt`,
			`for x in é É 界 _ 1; do case $x in [[:upper:]]) echo upper;; [[:lower:]]) echo lower;; [[:alnum:]]) echo alnum;; *) echo other;; esac; done`,
			"for x in '\u3000' '\u00a0' '\u2028' '\u0085' '，' '🌈' é 3; do " +
				`for p in '[[:blank:]]' '[[:space:]]' '[[:punct:]]' '[[:print:]]' '[[:graph:]]' '[[:cntrl:]]'; do [[ $x == $p ]] && printf '<%s:%s>' "$x" "$p"; done; done`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: utf8, script: script})
			})
		}
	}
}

func TestLinuxCacheBashByteExpansions(t *testing.T) {
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			`v=Âé©; IFS=é; printf '<%s>\n' $v`,
			`IFS=' é'; v='a éb'; w='a çb'; printf '<%s>' $v $w "$v"`,
			`f() { IFS=' ,'; v=' ,'; printf '<%s>' $v"$@" $v$@ $v$* $v"$*"; }; f a b; f '' b; f`,
			`f() { IFS=' ،'; v=' ،'; printf '<%s>' $v"$@" $v$@ $v$* $v"$*"; }; f a b; f '' b; f`,
			// When IFS starts with a non-space, the operand splits before
			// the outer suffix attaches to its final argument.
			`f() { IFS='، '; v=' ،'; printf '<%s>' $v${x:-$@،}s $v${x:-$v$@}s; echo; }; f; f ''; f a b; f 'a،' 'b،'`,
			// Separators alone can contribute an empty field. A bare
			// $@ with no arguments contributes none.
			`g() { printf '<%s>' "$#" "$@"; echo; }; f() { v=' :'; g $v${x:-$v$@}; g ${x:-$@$v}$v; g ${x:-$v$@}; g ${x:-$@}; }; IFS=': '; f; f ''; IFS='،: '; f; f a b`,
			`f() { IFS=' 界'; v=' 界'; printf '<%s>' $v"$@" $v${x:-$@} $v${x:+$@}; }; f a b; x=set; f a b`,
			`f() { IFS=' é'; v=' ç'; printf '<%s>' $v"$@" $v $v$*; }; f a b`,
			`f() { IFS=' é'; v=' é'; printf '<%s>' ${x:-$v"$@"}$@a ${x:-$v"$@"}a"$@" ${x:-$v$@}$@a; }; f; f ''; f b c`,
			`f() { IFS=' é'; v=' é'; printf '<%s>' ${x:-$v"$@"$@}a ${x:-$v$@"$@"}a; }; f; f b c`,
			`f() { IFS=' 界'; v=' 界'; x=set; printf '<%s>' ${x:+"$@"$v}a ${x:-"$@"$v}a ${x:+$v"$@"a}; }; f; f b c`,
			`f() { IFS=' 界'; v=' '; printf '<%s>' ${x:-"$@"$v}a; }; f a 界; f 界 b`,
			`f() { IFS='界 '; printf '<%s>' $* $@ "$*" "$@"; }; f 'a ' '' b; f 'a 界b' c; f ' ' b`,
			`f() { IFS=' é'; printf '<%s>' $* $@; }; f a éb; f a çb`,
			`f() { IFS=é; printf '<%s>' "$*" "$@" ${x:-"$*"} "${x:-$@}" ${x:-$@}; }; f a b; f 'aé' b`,
			`f() { IFS=界; printf '<%s>' "$*"$@ $@"$*" "x$@y"; }; f a b; f 界 b`,
			`f() { IFS=' é'; printf '<%s>' "x$@y" x"$@"y "$@"; }; f é b; f é`,
			`f() { IFS=é; printf '<%s>\n' "$*" "$@"; printf '<%s>\n' $* $@; }; f x y é z`,
			`v=é中áR; echo "${v^^}" "${v,,}" "${v^}" "${v,}"`,
			`v=é中áR; echo "${v#?}" "${v%?}" "${v#??}" "${v%??}" "${v#é}" "${v%áR}"`,
			`v=é中áR; echo "${v//?/Z}" "${v//é/Á}" "${v/中/é}"`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: utf8, script: script})
			})
		}
	}
}

func TestLinuxCacheBashPipefail(t *testing.T) {
	runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: `set -o pipefail; printf '%300000s' hello | true; echo $?`})
}
