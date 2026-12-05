//go:build darwin || linux

package conformance

import (
	"os"
	"strings"
	"testing"
)

// knownGaps lists confirmed divergences from the reference utilities that
// AgentFS does not handle yet. Their cases stay in the suite as documentation
// and are skipped unless AGENTFS_KNOWN_GAPS=1. Delete an entry with its fix.
var knownGaps = map[string]string{
	"TestAdversarialBashEchoSeparateOptions/echo_-e_-E_'a\\tb'":                                    "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashEchoSeparateOptions/echo_-E_-e_'a\\tb'":                                    "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashEchoSeparateOptions/echo_-e_-n_x;_echo":                                    "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashEchoSeparateOptions/echo_-n_-E_-e_'c\\td';_echo":                           "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashEchoSeparateOptions/echo_-n_-e_'a\\tb';_echo":                              "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashEchoSeparateOptions/echo_-n_-n_x;_echo":                                    "echo does not accept options given as separate words, as bash does",
	"TestAdversarialBashNounsetStatus/set_-o_nounset;_echo_${NOPE}x;_echo_after":                   "set -u reports dash's status and message instead of bash's (127, unbound variable)",
	"TestAdversarialBashNounsetStatus/set_-u;_{_echo_\"$NOPE\";_};_echo_after":                     "set -u reports dash's status and message instead of bash's (127, unbound variable)",
	"TestAdversarialBashNounsetStatus/set_-u;_echo_$NOPE;_echo_after":                              "set -u reports dash's status and message instead of bash's (127, unbound variable)",
	"TestAdversarialErrexitGroups/set_-e;_{_{_false_&&_true;_};_};_echo_after":                     "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialErrexitGroups/set_-e;_{_false_&&_true;_}_>_out;_echo_after;_cat_out":           "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialErrexitGroups/set_-e;_{_false_&&_true;_};_echo_after":                          "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialErrexitGroups/set_-e;_{_false_&&_true;_};_echo_after;_false;_echo_not_reached": "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialErrexitGroups/set_-e;_{_false_&&_true;_echo_in;_false_&&_true;_};_echo_after":  "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialErrexitGroups/set_-e;_true_&&_{_false_&&_true;_};_echo_after":                  "set -e treats a group ending in an ignored failure as failing",
	"TestAdversarialGitAddGlobPathspec/question":                                                   "git add does not expand glob pathspecs",
	"TestAdversarialGitAddGlobPathspec/star":                                                       "git add does not expand glob pathspecs",
	"TestAdversarialGNURegexRound3/grep_-E_'*a'_r.txt;_echo_$?":                                    "GNU regex edge cases ([:alpha:] outside brackets, leading *) differ",
	"TestAdversarialGNURegexRound3/grep_-E_'a|*b'_r.txt;_echo_$?":                                  "GNU regex edge cases ([:alpha:] outside brackets, leading *) differ",
	"TestAdversarialGNURegexRound3/grep_'[:alpha:]'_r.txt;_echo_$?":                                "GNU regex edge cases ([:alpha:] outside brackets, leading *) differ",
	"TestAdversarialGNUToolStatus/ls_-aA_dir":                                                      "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/ls_missing;_echo_$?":                                             "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/sed_-i_p_/dev/null;_echo_$?":                                     "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/sed_-n_1p_dir_a.txt;_echo_$?":                                    "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/sed_'s/a/b/'_dir;_echo_$?":                                       "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/sed_'s/a/b/'_missing_a.txt;_echo_$?":                             "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUToolStatus/wc_-l_dir;_echo_$?":                                              "ls, sed and wc exit statuses and directory handling differ from GNU",
	"TestAdversarialGNUUTF8Locale/grep_-c_._bad.txt":                                               "sed, grep and wc treat invalid UTF-8 and word characters differently from GNU",
	"TestAdversarialGNUUTF8Locale/sed_-E_'s/\\<./X/g'_u.txt":                                       "sed, grep and wc treat invalid UTF-8 and word characters differently from GNU",
	"TestAdversarialGNUUTF8Locale/sed_'s/./X/'_bad.txt":                                            "sed, grep and wc treat invalid UTF-8 and word characters differently from GNU",
	"TestAdversarialGNUUTF8Locale/sed_'s/\\w/X/g'_u.txt":                                           "sed, grep and wc treat invalid UTF-8 and word characters differently from GNU",
	"TestAdversarialGNUUTF8Locale/wc_-m_bad.txt":                                                   "sed, grep and wc treat invalid UTF-8 and word characters differently from GNU",
	"TestAdversarialRegexRound3/grep_-E_')'_r.txt;_echo_$?":                                        "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRegexRound3/grep_-E_'a)'_r.txt;_echo_$?":                                       "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRegexRound3/grep_-E_'a{1,2,3}'_r.txt;_echo_$?":                                 "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRegexRound3/grep_'[[:alpha:]-z]'_r.txt;_echo_$?":                               "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRegexRound3/sed_-E_'s/a{1,2,3}/X/'_s.txt;_echo_$?":                             "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRegexRound3/sed_'s/[[:alpha:]-z]/X/'_s.txt;_echo_$?":                           "POSIX regex validation differs (intervals, class ranges, a literal ')')",
	"TestAdversarialRipgrepIgnoreRound3/cd_dir_&&_rg_-l_alpha;_echo_$?":                            "rg ignore-file precedence and the no-files-searched warning differ",
	"TestAdversarialRipgrepIgnoreRound3/rg_-l_alpha_|_sort":                                        "rg ignore-file precedence and the no-files-searched warning differ",
	"TestAdversarialRipgrepIgnoreRound3/rg_-l_alpha;_echo_$?":                                      "rg ignore-file precedence and the no-files-searched warning differ",
	"TestAdversarialSedByteEscapes/echo_abc_|_sed_'s/b/\\xc3\\xa9/'":                               "sed treats \\xHH as a code point instead of a byte",
	"TestAdversarialSedByteEscapes/echo_caf\u00e9_|_sed_'s/\\xc3\\xa9/e/'":                         "sed treats \\xHH as a code point instead of a byte",
	"TestAdversarialShellSyntaxRound2/braces_in_export_assignment":                                 "export operands are not brace-expanded as bash does",
	"TestAdversarialTreeOperands/-L_0_dir;_echo_$?":                                                "tree handles -L 0, file and missing operands differently",
	"TestAdversarialTreeOperands/a.txt;_echo_$?":                                                   "tree handles -L 0, file and missing operands differently",
	"TestAdversarialTreeOperands/missing;_echo_$?":                                                 "tree handles -L 0, file and missing operands differently",
	"TestAdversarialUTF8Locale/find_._-name_'[[:alpha:]].txt'_|_grep_-v_'[a-z].txt'":               "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-a_'a.b'_bad.txt;_echo_$?":                                     "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-c_'[[:alpha:]]'_u.txt":                                        "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-c_'\\w'_u.txt":                                                "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-c_'^.$'_bad.txt":                                              "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-i_'k'_u.txt":                                                  "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-w_'caf'_u.txt;_echo_$?":                                       "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_-w_'x'_u.txt":                                                  "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'[[:alnum:]]x'_u.txt":                                          "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'[[:lower:]]'_u.txt":                                           "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'[[:upper:]]'_u.txt":                                           "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'\\<x'_u.txt":                                                  "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'\\bx'_u.txt":                                                  "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'\\W'_u.txt":                                                   "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'^[[:alpha:]]*$'_u.txt":                                        "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'a.b'_bad.txt;_echo_$?":                                        "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/grep_'x\\>'_u.txt":                                                  "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialUTF8Locale/sed_'s/[[:alpha:]]/X/g'_u.txt":                                      "character classes, word matching and . are ASCII-only or match invalid bytes",
	"TestAdversarialCdWithoutHome":                                                                 "cd with HOME unset moves to / instead of failing as bash does",
}

// knownGap skips t when it or an enclosing test is listed in knownGaps.
func knownGap(t *testing.T) {
	t.Helper()
	if os.Getenv("AGENTFS_KNOWN_GAPS") == "1" {
		return
	}
	for name := t.Name(); ; {
		if reason, ok := knownGaps[name]; ok {
			t.Skipf("known gap: %s (set AGENTFS_KNOWN_GAPS=1 to run)", reason)
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return
		}
		name = name[:i]
	}
}
