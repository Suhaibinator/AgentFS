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

These comparisons reproduce cases from [#35](https://github.com/Suhaibinator/AgentFS/issues/35).
The Linux reference uses default noninteractive Bash and GNU utilities.
For example, Bash diagnoses the failed redirect in
`export X=1 >missing/out; echo survived`, leaves X unset and runs the
following command. The audit's POSIX shell exits early. The Bash case is
in `TestLinuxCacheBashAssignments`. The macOS-only observations in the audit
are useful for cross-platform testing. The reference for `uniq -du`,
recursive `grep` prefixes and locale-sensitive sorting remains GNU/Linux.

| Cases | Native comparisons |
| --- | --- |
| Assignment order, field splitting, errexit in substitutions, byte and character counts, globbing, CDPATH, PWD and pipefail | [Bash scripts](../conformance/bash_parity_linux_test.go) |
| Function locals, multibyte reads, numeric tests, shifts, padded conversions and overflow | [Builtins](../conformance/builtin_parity_linux_test.go) and [printf](../conformance/printf_parity_linux_test.go) |
| Open input descriptors after overwrites, moves and unlinks, shared offsets and permission failures | [Redirections](../conformance/redirection_parity_linux_test.go) |
| Read-only destinations, forced copies, umask, empty operands, missing parents, find globs and deletion of dot | [File utilities](../conformance/file_utilities_linux_test.go) |
| Directory links after replacing a tracked file with a private directory, including `ls link/` and `tree -d` | [Listings](../conformance/listing_links_linux_test.go) and [mount boundaries](../shell/resolve_read_test.go) |
| Search flag order, grep character classes, sed pattern spaces, head offsets, seq operands and wc counts | [Text utilities](../conformance/text_parity_linux_test.go) |
| Malformed ignore ranges and names containing newlines, relative status, negative log counts, tag precedence, binary detection and diff attributes | [Git ignores](../conformance/commands_linux_test.go) and [Git comparisons](../conformance/git_parity_linux_test.go) |
| Switching branches with ignored files | [Git switches](../conformance/git_switch_ignored_linux_test.go) |

The following differences from #35 are still observable. Each example
starts in a fresh directory. The last one requires a Git repository with
a tracked `dir/file` on the current branch and no `dir` on branch `other`.

| Script | Native result | AgentFS |
| --- | --- | --- |
| `{ echo first; seen=$(cat out); } >out; echo "$seen"` | Prints `first` | Prints an empty line because the group buffers redirected output |
| `mkdir d; touch d/file; find d -type d -size +0c` | Prints `d` on filesystems with nonzero directory sizes | Directory size is zero |
| `mkdir -p d/sub; cd d/sub; mv ../../d ../../renamed` | Renames the parent directory | Refuses to move an ancestor of the saved working directory |
| `cd dir; git switch other` | Switches to the target branch | Refuses a switch that would remove the saved working directory |
