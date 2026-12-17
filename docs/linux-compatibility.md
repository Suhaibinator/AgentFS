# Open Linux compatibility bugs

The [Linux reference](../.github/linux-reference/README.md) defines expected
behavior for [#41](https://github.com/Suhaibinator/AgentFS/issues/41).
The command matrix checks concrete scripts. Passing it does not certify
every flag combination. This list records additional reproductions found
during that work. The wider command audit is tracked in
[#35](https://github.com/Suhaibinator/AgentFS/issues/35).

Use an otherwise empty directory with a regular file `a.txt` containing
`alpha\nbeta\n` and a symbolic link `link` pointing to `a.txt`. Run each
script independently under the reference shell and in a fresh AgentFS
mount of that fixture. Status is zero unless shown. These discrepancies
also occur without a disk cache.

| Script | Expected on the pinned Linux image | Observed in AgentFS |
| --- | --- | --- |
| `rg -P 'a(?=l)' a.txt` and `grep -P 'a(?=l)' a.txt` | Print `alpha` with the PCRE2 engine | Reject `-P` with status 2 |
| `rg --color=always --colors match:fg:green alpha a.txt` | Use green for matches | Reject custom colors with status 2. Forced color uses the default palette |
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
