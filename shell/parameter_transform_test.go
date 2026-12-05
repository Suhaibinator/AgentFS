package shell

import (
	"strings"
	"testing"
)

func TestScalarParameterTransforms(t *testing.T) {
	for _, tt := range []struct {
		name, script, output string
	}{
		{
			"quoted pattern and anchor",
			`x='#ab*bc%'; p='[ab]'
printf '<%s>\n' "${x/'#'/X}" "${x/#ab/Z}" "${x/'*'/X}" "${x//$p/!}" "${x/%bc%/X}"`,
			"<Xab*bc%>\n<#ab*bc%>\n<#abXbc%>\n<#!!*!c%>\n<#ab*X>\n",
		},
		{
			"substring of UTF-8 with arithmetic",
			`x=é中ár; offset=1; length=3
printf '<%s>\n' "${x:offset+1}" "${x:offset:length-1}" "${x: -2:1}"`,
			"<ár>\n<中á>\n<á>\n",
		},
		{
			"unset substring does not evaluate bounds",
			`set -u
x=ok
printf '<%s>\n' "${x:1}"
set +u
printf '<%s>\n' "${X_MISSING:1/0:1/0}"`,
			"<k>\n<>\n",
		},
		{
			"case patterns",
			`x=héLLO; p='[hL]'
printf '<%s>\n' "${x^^}" "${x,,}" "${x^$p}" "${x,}" "${x,,$p}"`,
			"<HÉLLO>\n<héllo>\n<HéLLO>\n<héLLO>\n<héllO>\n",
		},
		{
			"virtual operands are expanded once",
			`x='a b a'; label='~host-user'; printf '%s\n' "${x//$(echo a; echo ran >>log)/$label}"
cat log`,
			"~host-user b ~host-user\nran\n",
		},
		{
			"expanded result follows outer quoting",
			`x=ABC,DEF; IFS=,
printf '<%s>\n' "${x,,}" ${x,,}`,
			"<abc,def>\n<abc>\n<def>\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, stdout, stderr := runScript(t, syntaxWorkspace(t), tt.script)
			if status != 0 || stdout != tt.output || stderr != "" {
				t.Fatalf("status = %d, stdout = %q, stderr = %q; want stdout = %q", status, stdout, stderr, tt.output)
			}
		})
	}
}

func TestScalarParameterTransformLimits(t *testing.T) {
	for _, tt := range []struct {
		name, script, diagnostic string
		want                     int
	}{
		{"slice before start", `x=abc; printf '%s\n' "${x:2:-2}"; echo skipped`, "substring expression < 0", 1},
		{"slice mutation", `echo skipped; x=abc; echo "${x:(y=1):1}"`, "unsupported shell arithmetic", 2},
		{"nested unsupported replacement", `echo skipped; printf '%s\n' "${x/a/$(echo <(pwd))}"`, "process substitution is unsupported", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, stdout, stderr := runScript(t, syntaxWorkspace(t), tt.script)
			if status != tt.want || stdout != "" || !strings.Contains(stderr, tt.diagnostic) {
				t.Fatalf("status = %d, stdout = %q, stderr = %q", status, stdout, stderr)
			}
		})
	}
}

func TestScalarParameterReplacementOutputLimit(t *testing.T) {
	value := strings.Repeat("a", 2000)
	replacement := strings.Repeat("b", 1000)
	script := "x=" + value + " y=" + replacement + "; echo \"${x//a/$y}\""
	status, stdout, stderr := runScript(t, syntaxWorkspace(t), script)
	if status == 0 || stdout != "" || !strings.Contains(stderr, "shell expansion exceeds") {
		t.Fatalf("status = %d, stdout bytes = %d, stderr = %q", status, len(stdout), stderr)
	}
}
