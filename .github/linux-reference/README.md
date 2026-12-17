# Linux command reference

Run `scripts/linux-test.sh` for the full offline suite or
`scripts/linux-test.sh -race -count=1 ./conformance -run TestLinuxCache`
for the disk cache comparisons. The image supplies the native test oracles.
AgentFS does not start these programs at runtime.

The pinned Debian trixie image on x86-64 supplies Bash 5.2.37, GNU grep 3.11,
coreutils 9.7, sed 4.9, findutils 4.10.0 and Git 2.47.3. The Dockerfile
adds tree 2.2.1 and ripgrep 14.1.1 with PCRE2 10.43 and JIT. Searches use
ripgrep's default regex engine unless a test explicitly selects another.

The Linux matrix runs noninteractive `bash -c` without a TTY, with stdin
from `/dev/null` unless redirected, separate stdout and stderr pipes,
`TERM=dumb`, `TZ=UTC`, `LC_ALL=C` (or `C.UTF-8` for UTF-8 locale tests),
umask 022, an empty ripgrep config, a temporary HOME and a restricted PATH.
It compares the same scripts on scratch space, a plain mount, and cold,
reopened and evicted disk snapshots. It checks stdout, stderr, exact status,
working directory, paths, modes, link targets and contents after session
restore. Only the temporary root becomes `/work`. When traversal order is
undefined, the script itself sorts results on both sides.

Treat native differences as compatibility bugs. Keep diagnostics, status
and side effects in the comparison, including when the disk cache is off.
