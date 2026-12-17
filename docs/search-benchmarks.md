# Recursive search measurements

Run `scripts/benchmark-search.sh` on Linux with Go, Git, and the
[reference ripgrep](../.github/linux-reference/README.md). The clone must
include commit `2eb6b15e5e715b31df0619d7bec45277519758e2` (the previous
implementation). The script extracts that commit to a temporary directory,
copies the same test harness into it and runs both revisions. It leaves the
checkout alone. Set `AGENTFS_BENCH_RUNS` to change the default 30 rounds.

The fixture is a real Git tree with 64 directories and 2,048 distinct
4,096-byte files (8 MiB, 60,879-byte gzip archive). Every query runs
`rg -lF rare_search_marker .`. The harness checks all 21 matching paths,
the exit status and empty stderr. Sorting happens outside the timer.
Native runs start a new process on the checked-out tree. Files are already
in the OS page cache. AgentFS runs include creating a private workspace and
shell, executing the command and collecting output. Cache and provider
construction are outside the timer. Opening and validating the pack at
first use is timed.

The GitHub adapter uses an in-process HTTP transport. The harness counts
requests for commit metadata, the archive redirect and the download, and
fails on any tree, blob or unexpected request. There is no network delay
or rate limiting. The authorization callback only counts local checks.
Hosts should make checking current grants cheap because the wrapper
revalidates each lookup. These measurements isolate local work. Actual
cold queries also pay network latency and transfer time.

## Results

Measured at `52428dd` on Linux 6.18.64 amd64, AMD EPYC 9V74 with a
four-CPU quota and 16 GiB memory limit, Go 1.27.5 and ripgrep 14.1.1.
Each cell gives p50 / p95 wall-clock **milliseconds per query**, using
nearest ranks over 30 or 120 queries after one discarded warm-up round.
Each concurrent session uses a separate snapshot wrapper. The only
shared snapshot resource is the optional disk cache.

| Configuration | 1 session | 4 sessions | HTTP requests per round (1 / 4) | Grant checks per query (1 / 4) |
| --- | ---: | ---: | ---: | ---: |
| Previous, cold | 27.8 / 40.6 | 36.7 / 43.9 | 3 / 12 | 6,275 / 6,275 |
| Previous, resident | 6.8 / 10.2 | 10.3 / 13.4 | 0 / 0 | 6,274 / 6,274 |
| Current memory only, cold | 25.4 / 47.8 | 29.7 / 35.4 | 3 / 12 | 6,275 / 6,275 |
| Current memory only, resident | 6.4 / 8.6 | 10.9 / 15.5 | 0 / 0 | 6,274 / 6,274 |
| Shared disk, cold | 31.6 / 42.8 | 41.6 / 78.4 | 3 / 3 | 6,277 / 6,275.5 |
| Shared disk, resident | 5.9 / 6.7 | 20.1 / 23.2 | 0 / 0 | 6,274 / 6,274 |
| Shared disk, reopened | 15.6 / 18.3 | 29.8 / 48.3 | 0 / 0 | 6,274 / 6,274 |
| Native, warm filesystem | 8.8 / 11.7 | 16.3 / 20.2 | 0 / 0 | 0 / 0 |

Cold rounds use fresh wrappers and a new security domain on disk, forcing
a miss. Resident rounds reuse the wrappers from warm-up. In shared disk
mode one retains the downloaded archive in memory and peers read verified
blob ranges. Reopened rounds close and reopen the cache and replace **all**
wrappers before every round. The previous implementation has no reusable
snapshot after discarding the wrappers, so the relevant comparison for
reopened sessions is its cold row. The native row uses the first native
run. The script repeats that control with the second checkout to show
run-to-run variation.

| Configuration | Go allocation per query, MiB (1 / 4) | Retained Go heap across all sessions, MiB (1 / 4) | Snapshot bytes on disk |
| --- | ---: | ---: | ---: |
| Previous, cold | 19.55 / 19.50 | 8.51 / 33.85 | 0 |
| Previous, resident | 8.98 / 8.95 | 8.46 / 33.85 | 0 |
| Current memory only, cold | 19.62 / 19.56 | 8.48 / 33.86 | 0 |
| Current memory only, resident | 9.03 / 9.01 | 8.49 / 33.78 | 0 |
| Shared disk, cold | 20.53 / 12.99 | 8.46 / 9.91 | 8,544,168 |
| Shared disk, resident | 9.03 / 9.40 | 8.46 / 9.91 | 8,544,168 |
| Shared disk, reopened | 10.54 / 10.48 | 0.49 / 1.95 | 8,544,168 |

Allocations are the change in Go's TotalAlloc during timed waves divided by
query count. Retained heap is the approximate post-GC change in HeapAlloc
with the last wrappers still reachable. Neither includes OS page cache. The
disk budget is 16 MiB. Native uses an 8 MiB working tree plus Git metadata
and no additional snapshot. Observed peak RSS for one native process was
5,804 KiB, sampled from Linux VmHWM across five untimed runs. Process RSS
and Go heap measure different things.

Publishing and rechecking data costs CPU. With one long-lived wrapper,
both resident configurations keep the downloaded snapshot in memory.
The disk cache saves downloads for new wrappers and reduces the memory
retained by concurrent sessions. These local scans do not require a
separate index. Every search still walks the effective private tree,
including edits and ignore files.

One fresh wrapper with a prepopulated disk took 15.6 ms at p50, compared
with 27.8 ms to start with an empty memory cache on the baseline.
Populating disk on the first search took 31.6 ms at p50. Four cold wrappers
shared three requests per round, compared with twelve for independent
memory caches. Their resident searches retained 9.91 MiB of Go heap in
total and ran at 20.1 ms p50, compared with 33.78 MiB and 10.9 ms when
retaining four independent memory snapshots. Reopening a pack saves
memory and network requests at the cost of checking each blob on read.
