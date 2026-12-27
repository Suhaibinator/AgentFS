# Linux command compatibility

The [Linux reference](../.github/linux-reference/README.md) defines expected
behavior for [#41](https://github.com/Suhaibinator/AgentFS/issues/41).
The command matrix checks concrete scripts. Passing it does not certify
every flag combination. This list records additional reproductions found
during that work. The wider command audit is tracked in
[#35](https://github.com/Suhaibinator/AgentFS/issues/35).

## Open compatibility bugs

Use an otherwise empty directory with a regular file `a.txt` containing
`alpha\nbeta\n` and a symbolic link `link` pointing to `a.txt`. Run each
script independently under the reference shell and in a fresh AgentFS
mount of that fixture. Status is zero unless shown. These discrepancies
also occur without a disk cache.

| Script | Expected on the pinned Linux image | Observed in AgentFS |
| --- | --- | --- |
| `rg -P 'a(?=l)' a.txt` and `grep -P 'a(?=l)' a.txt` | Print `alpha` with the PCRE2 engine | Reject `-P` with status 2 |
| `rg 'a(?-u:.)' a.txt` | Print `alpha` | Reject a switch inside part of a pattern with status 2. The matcher currently uses one alphabet per invocation |
| `rg --sort created alpha a.txt` and `rg --sort accessed alpha a.txt` | Print `alpha` and order multiple inputs by creation or access time | Reject these keys with status 2. The VFS records modification times only |
| `rg --version` | Report ripgrep 14.1.1 and build features | Reject the flag with status 2 |
| `rg --help` and `help test` | Print the native command documentation | Print shorter help for the implemented options |
| `ls -l a.txt` | Include link count, ownership, size and modification time | Show only mode and name |
| `echo changed >link` | Change `a.txt` | Fail with status 1, preserving both entries |

For an additional ignore-file case, add a file named `.ignore` containing
the bytes `EF BB BF` followed by `/a.txt\n`. With `rg -l alpha .`, ripgrep
14.1.1 keeps the byte order mark in the pattern and lists `./a.txt`.
AgentFS retains its existing ripgrep 15 behavior, strips the mark and
returns status 1. The distinction affects ignore rules, separately from
decoding the content of the files being searched.

Keep the same-mount boundary when addressing the redirection case. Text
reads follow virtual links inside the mount. No command may use a link to
access another workspace or the host cache. Any new flag should get
native comparison cases for the plain, cold, warm and evicted paths.

## Command audit coverage

The [audit in #35](https://github.com/Suhaibinator/AgentFS/issues/35) compared
several operating systems and shells. The table maps its 56 cases to native
comparisons against the Linux reference. It includes coverage added in
[#42](https://github.com/Suhaibinator/AgentFS/pull/42). The original audit
scripts were unavailable, so these tests reconstruct the reported examples.

- **Shell selection.** In default Bash, `export X=1 >missing/out; echo survived`
  reports the failed redirect, leaves X unset and prints `survived`. The POSIX
  shell in the audit exits early.
- **Platform choices.** The Linux comparisons use GNU behavior for blocked
  paths with `rm -f`, binary matches, recursive grep prefixes, shared input
  positions and `uniq`. Sorting uses byte order under `C` and `C.UTF-8`. Both
  put `B` before `a`. The audit's macOS locale was `en_US.UTF-8`.
- **Directory metadata.** A virtual directory counts as one 4 KiB block
  for `find -size`. The native checks cover zero versus positive sizes
  because exact allocation varies by filesystem. [Unit tests](../shell/find_expression_test.go)
  check rounding for the virtual size.
- **Workspace boundaries.** A rename can move the working directory within
  its mount. An explicit Git switch can leave it as a private directory.
  The [move guards](../shell/edit_test.go), [checkout guards](../shell/git_switch_ignored_test.go)
  and [link checks](../shell/resolve_read_test.go) exercise cases that must
  still fail to preserve the workspace.

| Audit cases | Native comparisons |
| --- | --- |
| `ignore_malformed_range`, `ignore_newline` | [`TestLinuxCacheGitIgnore`](../conformance/commands_linux_test.go) |
| `relative_status`, `negative_log_limit` | [`TestLinuxCacheGitStatusAndLog`](../conformance/git_parity_linux_test.go), [`TestLinuxGitNegativeLocalCount`](../conformance/git_parity_linux_test.go) |
| `literal_tag_name`, `ambiguous_ref` | [`TestLinuxGitRevisionPrecedence`](../conformance/git_parity_linux_test.go) |
| `late_nul`, `diff_attribute` | [`TestLinuxCacheGitBinaryWindow`](../conformance/git_parity_linux_test.go), [`TestLinuxCacheGitDiffAttributes`](../conformance/git_parity_linux_test.go) |
| `switch_ignored_file`, `switch_removes_cwd` | [`TestLinuxGitSwitchIgnoredFiles`](../conformance/git_switch_ignored_linux_test.go), [`TestLinuxGitSwitchKeepsWorkingDirectory`](../conformance/git_switch_ignored_linux_test.go) |
| `special_redirection`, `assignment_redirection`, `assignment_argument_order`, `bash_errexit` | [`TestLinuxCacheBashAssignments`](../conformance/bash_parity_linux_test.go), [`TestLinuxCacheBashConditionalSubstitution`](../conformance/bash_parity_linux_test.go) |
| `assignment_quoted_at`, `bash_star_ifs`, `parameter_length` | [`TestLinuxCacheBashFields`](../conformance/bash_parity_linux_test.go) |
| `bash_unclosed_bracket`, `case_equivalence` | [`TestLinuxCacheBashPatterns`](../conformance/bash_parity_linux_test.go) |
| `cd_search_path`, `pwd_assignment` | [`TestLinuxCacheBashDirectories`](../conformance/bash_parity_linux_test.go) |
| `pipefail_early_exit` | [`TestLinuxCacheBashPipefail`](../conformance/bash_parity_linux_test.go) |
| `bash_local`, `read_multibyte` | [`TestLinuxCacheLocalAndRead`](../conformance/builtin_parity_linux_test.go) |
| `bash_numeric_test`, `bash_large_shift` | [`TestLinuxCacheConditionalIntegers`](../conformance/builtin_parity_linux_test.go), [`TestLinuxCacheArithmeticShifts`](../conformance/builtin_parity_linux_test.go) |
| `printf_padding`, `printf_overflow` | [`TestLinuxCachePrintfConversions`](../conformance/printf_parity_linux_test.go) |
| `stdin_snapshot`, `documented_group_output` | [`TestLinuxCacheRedirectInput`](../conformance/redirection_parity_linux_test.go), [`TestLinuxCacheRedirectOutput`](../conformance/redirection_parity_linux_test.go) |
| `cp_readonly`, `cp_force_mode`, `cp_umask` | [`TestLinuxCacheCopyReadOnly`](../conformance/file_utilities_linux_test.go), [`TestLinuxCacheCopyModes`](../conformance/file_utilities_linux_test.go) |
| `mv_cwd` | [`TestLinuxCacheMoveWorkingDirectory`](../conformance/file_utilities_linux_test.go) |
| `rm_empty`, `touch_empty`, `touch_missing`, `rm_blocked` | [`TestLinuxCacheMissingEditOperands`](../conformance/file_utilities_linux_test.go) |
| `find_directory_size`, `find_delete_dot`, `find_c_glob` | [`TestLinuxCacheFindUtilities`](../conformance/file_utilities_linux_test.go) |
| `wc_c_words`, `grep_unicode_space` | [`TestLinuxCacheWCWords`](../conformance/text_parity_linux_test.go), [`TestLinuxCacheLocaleClasses`](../conformance/text_parity_linux_test.go) |
| `rg_flag_order`, `sed_pattern_space`, `seq_leading_space` | [`TestLinuxCacheRipgrepWordLineOrder`](../conformance/text_parity_linux_test.go), [`TestLinuxCacheSedPatternSpace`](../conformance/text_parity_linux_test.go), [`TestLinuxCacheSeqLeadingSpace`](../conformance/text_parity_linux_test.go) |
| `head_repeated_stdin` | [`TestLinuxCacheHeadSharedInput`](../conformance/text_parity_linux_test.go) |
| `grep_binary_anchor`, `grep_implicit_path`, `head_heredoc`, `tail_zero_stdin`, `uniq_unterminated`, `uniq_both_filters`, `sort_collation` | [`TestLinuxCacheGNUTextBehavior`](../conformance/text_parity_linux_test.go) |
| `documented_ls_symlink`, `documented_tree_symlink` | [`TestLinuxCacheDirectoryLinkListings`](../conformance/listing_links_linux_test.go) |

Related Linux comparisons exercise [redirect target expansion](../conformance/redirect_words_linux_test.go),
[declarations](../conformance/declarations_linux_test.go), and shared input
offsets after [`head` and `tail`](../conformance/head_tail_linux_test.go)
or [`grep`](../conformance/grep_offsets_linux_test.go).

The [redirection tests](../conformance/redirection_parity_linux_test.go)
also check diagnostic order when the two streams share a file or pipe.
For example, `sed -n p a.txt missing 2>&1` reports the missing file before
flushing a short `a.txt`. GNU `grep` flushes earlier matches before
reporting a missing input.

Some failures intentionally differ from the GNU utilities. AgentFS rolls
back a failed multi-operand edit, rejects an empty recursive copy
destination, and prints usage for its supported options. See the
[file operation tests](../shell/edit_test.go) for the rollback and
working directory guarantees.

## Additional edge cases

The [nested parameter tests](../conformance/quoted_nested_linux_test.go)
check that an assignment can select a later `$@` in the same word and
that each command substitution runs once. The [bracket tests](../conformance/nested_brackets_linux_test.go)
compare Bash and GNU `find` when an equivalence class contains a bracket
or a wildcard can match more than one part of a name.

Some combinations still differ from the Linux reference.

- With `x` unset and the default `IFS`, mixing quoted and unquoted `$@`
  in `f() { printf '<%s>' p${x:-$@"$@"}s; }; f '' ''` prints `<p><s>`
  in Bash. AgentFS prints `<p><><s>`.
- Some malformed bracket expressions differ from Bash. For patterns
  with hundreds of ambiguous brackets separated by stars, enforcing
  Bash's matching order can exceed Go's regular expression nesting
  limit. AgentFS then tries the same pattern without the ordering rule.
- AgentFS reads each `.gitattributes` file once per diff or show command.
  Git can repeat a warning for an invalid attribute name when it rereads
  the file. Both ignore the entire malformed rule.
- When standard output and diagnostics share a destination, the order
  of large, colorized `rg` results can differ at a buffer boundary.
  Without `--sort path`, native parallel searches can also return files
  in a different order.
