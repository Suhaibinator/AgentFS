# Linux command reference

Run `scripts/linux-test.sh` for the full offline suite or
`scripts/linux-test.sh -race -count=1 ./conformance -run TestLinuxCache`
for the disk cache comparisons. The image supplies the native test oracles.
AgentFS does not start these programs at runtime.

The pinned Debian trixie image on x86-64 supplies Bash 5.2.37, GNU grep 3.11,
coreutils 9.7, diffutils 3.10, sed 4.9, findutils 4.10.0 and Git 2.47.3.
Go formatting comparisons use the image's own `gofmt`. The Dockerfile
adds tree 2.2.1 and ripgrep 14.1.1 with PCRE2 10.43 and JIT. Searches use
ripgrep's default regex engine unless a test explicitly selects another.

The Linux matrix runs noninteractive `bash -c` without a TTY, with stdin
from `/dev/null` unless redirected, separate stdout and stderr pipes,
`TERM=dumb`, `TZ=UTC`, `LC_ALL=C` (or `C.UTF-8` for UTF-8 locale tests),
umask 022, an empty ripgrep config, a temporary HOME and a restricted PATH.
It compares the same scripts on scratch space, a plain mount, and cold,
reopened and evicted disk snapshots. It checks stdout, stderr, exact status,
working directory, paths, modes, link targets and contents after session
restore. The temporary root becomes `/work`. For `rg --stats` and `rg --json`,
the tests normalize elapsed times after checking their format. The comparison
preserves counters, units and the order of JSON events. When traversal order
is undefined, the script itself sorts results on both sides.

Treat native differences as compatibility bugs. Keep diagnostics, status
and side effects in the comparison, including when the disk cache is off.

`TestLinuxCacheCommands` checks the registered shell command set and runs
a script per command after a mandatory recursive search. It asserts one
initial fill, zero further downloads on a warm cache and one refill after
eviction. The Git case uses a real reference commit with its Git directory
outside the worktree. Permission cases run without root privileges and
compare a mode-000 file to a denied provider read. Both require a mount.

Two special cases have narrower comparisons. Built-in help describes the
installed shell, so the test checks successful help lookup with its output
redirected. For the custom `apply_patch` extension there is no Debian
counterpart. The reference makes the equivalent file edit with `printf`.
The byte-for-byte final tree and command output are still checked.

See the [open Linux compatibility bugs](../../docs/linux-compatibility.md)
for scripts that still differ and the expected native behavior.
