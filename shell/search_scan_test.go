package shell

import (
	"bytes"
	"strings"
	"testing"
)

func TestRipgrepLiteralPrefix(t *testing.T) {
	const text = "skip\nbefore\nx needle\nafter\n"
	for _, tc := range []struct {
		name        string
		args        []string
		input, want string
	}{
		{"context and offsets", []string{"-nb", "-B1", "-A1", "needle"}, text, "2-5-before\n3:12:x needle\n4-21-after\n"},
		{"context without numbers", []string{"-B2", "-A1", "needle"}, text, text},
		{"NUL records", []string{"--null-data", "-nb", "-B1", "-A1", "needle"}, "skip\nrow\x00before\x00x needle\x00after", "2-9-before\x003:16:x needle\x004-25-after\x00"},
		{"false prefix", []string{"-nb", "needle[0-9]"}, "skip\nneedle?\nneedle7\n", "3:13:needle7\n"},
		{"match offset", []string{"-bo", "needle"}, "skip\nother\nxx needle", "14:needle\n"},
		{"late record", []string{"-nb", "needle"}, strings.Repeat("skip\n", 2000) + "needle", "2001:10000:needle\n"},
		{"late match offset", []string{"-nbo", "needle"}, strings.Repeat("skip\n", 2000) + strings.Repeat("x", 128) + "needle", "2001:10128:needle\n"},
		{"long record", []string{"-nbo", "needle"}, "skip\n" + strings.Repeat("x", 10000) + "needle", "2:10005:needle\n"},
		{"binary", []string{"-nb", "needle"}, "x\nother\x00needle\n", "binary file matches (found \"\\0\" byte around offset 7)\n"},
		{"binary as text", []string{"-anb", "needle"}, "x\nother\x00needle\n", "2:2:other\x00needle\n"},
		{"UTF-16 BOM", []string{"-nb", "N"}, "\xff\xfeX\x00\n\x00N\x00", "2:2:N\n"},
		{"transcoded", []string{"-nb", "--encoding", "windows-1252", "needle"}, "\xe9\nneedle\n", "2:3:needle\n"},
		{"CRLF", []string{"-nb", "--crlf", "needle"}, "skip\r\nneedle\r\n", "2:6:needle\r\n"},
		{"multiline", []string{"-Unb", `needle\nnext`}, "skip\nabc needle\nnext hit\n", "2:5:abc needle\n3:16:next hit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			call := &Call{Args: tc.args, Stdin: strings.NewReader(tc.input), HasStdin: true, Stdout: &out, Stderr: &stderr}
			if err := rgCommand(t.Context(), call); err != nil || out.String() != tc.want || stderr.Len() != 0 {
				t.Fatalf("rg %q: error %v, stdout %q, stderr %q, want stdout %q", tc.args, err, out.String(), stderr.String(), tc.want)
			}
		})
	}
}
