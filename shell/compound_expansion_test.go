package shell

import "testing"

func TestCompoundExpansion(t *testing.T) {
	for _, test := range []struct {
		name, script, stdout string
	}{
		{
			"substitution status and preceding assignments",
			`true; echo "a$(false)b:$?:c$(echo $?)d:$?"; A=1 B=$(echo "$A"); echo "$B"`,
			"ab:1:c1d:0\n1\n",
		},
		{
			"positional words with empty IFS",
			`show() { for arg in $@ $*; do echo "<$arg>"; done; echo "<$*>"; }
IFS=; show 'a b' '' c`,
			"<a b>\n<c>\n<a b>\n<c>\n<a bc>\n",
		},
		{
			"unquoted positional words with mixed IFS separators",
			`show() { for arg in $@ $*; do echo "<$arg>"; done; }
IFS=' :'; show ' x  ' '   : y  ' a; show x ::y`,
			"<x>\n<y>\n<a>\n<x>\n<y>\n<a>\n<x>\n<>\n<y>\n<x>\n<>\n<y>\n",
		},
		{
			"case patterns with expansion and quoting",
			`pattern='a\*'; case 'a*' in $pattern) echo escaped;; esac
case '.a/b' in ?a?b) echo slash;; esac
case '-' in [x"-"z]) echo hyphen;; esac
case 'a
b' in a?b) echo newline;; esac`,
			"escaped\nslash\nhyphen\nnewline\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, out, diagnostic := runScript(t, syntaxWorkspace(t), test.script)
			if status != 0 || out != test.stdout || diagnostic != "" {
				t.Fatalf("status %d, stdout %q, stderr %q; want status 0 and stdout %q", status, out, diagnostic, test.stdout)
			}
		})
	}
}
