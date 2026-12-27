# AgentFS

AgentFS is an embeddable Go workspace for coding agents. A host exposes one tool, `exec`, for navigating repositories, searching their contents, editing files, and publishing commits. The shell interprets commands against a virtual filesystem without cloning repositories or launching host processes.

The module path is `github.com/Suhaibinator/AgentFS` and the minimum Go version is 1.27.4. Run `go test -run Example -v .` from this checkout for a working example that mounts a repository, searches it, and reads a second output page. A host can add the checkout to its local Go workspace with `go work use /path/to/AgentFS`.

## Try it interactively

`cmd/agentfs-shell` lets you type commands into a workspace as an agent would, from a terminal:

```sh
go run ./cmd/agentfs-shell --mount /repo=.
agentfs:/$ cd /repo && git status
```

The session lives in the state file (`--state FILE`, default `./agentfs-state.pb.zst`) and its repositories in `FILE.remote.json` beside it. The state file is binary: the same Zstandard-compressed protobuf snapshot that `vfs.EncodeState` writes for the service, with the service's default 32 MiB limit. Every command loads the workspace from the state file, runs, and saves it back, so a later run continues with the same directory, variables, functions, edits, local commits and pushes, with or without flags. `--mount PATH=DIR` (repeatable) imports DIR's files, executable bits and symbolic links, without `.git` or the session's own files, as one commit on branch `main` of an in-memory repository mounted at PATH, if the session does not mount PATH yet. After that the session no longer reads DIR, and host files never change. The remote file holds a full copy of every imported file, and the repositories stay in memory, so a session uses several times the imported size. Imports are capped at 64 MiB; raise the cap with `--max-import MiB`. Without the state file, the next run starts a fresh workspace on the saved repositories, keeping their pushes.

`--github PATH=OWNER/REPO[@REF]` (repeatable) mounts a GitHub repository at PATH, at a branch, tag or commit, or by default at the repository's default branch:

```sh
go run ./cmd/agentfs-shell --github /cli=cli/cli --github /fzf=junegunn/fzf
agentfs:/$ cd /cli && gh pr list -L 5
```

Files are read from the GitHub API as commands need them, through a 64 MiB object cache. Recursive `grep` and `rg` download the repository's archive once and search it in memory, keeping up to 256 MiB of archives. An archive that cannot be verified against its commit is not used: the search falls back to ordinary reads without printing a cache diagnostic. `gh pr`, `gh issue`, `gh run` and `gh api` work inside a GitHub mount. The token comes from `GITHUB_TOKEN`, then `GH_TOKEN`, then `gh auth token`. It is read on every run and never saved or printed. Without one, GitHub mounts use anonymous access, which GitHub limits to 60 requests an hour, and most `gh` commands fail.

GitHub mounts are read-only. Edits, `git add`, `git commit`, `git diff` and `git log` work in the workspace, but `git push` and `gh` commands that change GitHub, such as `gh pr comment`, are refused. `--allow-writes` allows both for this run and names the repositories it exposes. The remote file records each GitHub mount as `github:OWNER/REPO[@REF]`, so later runs need no flags. A GitHub mount stays at the commit it started on across runs, even when the branch moves on GitHub; `:reset` mounts the branch's latest commit.

Type `:help` for help, `:reset` to start a fresh session, and `:quit`, `exit` or Ctrl-D to leave. `:reset` mounts this run's `--mount` directories and `--github` repositories, or without flags, the sources recorded in the remote file. It names each source before mounting it, so check them if the remote file came from someone else. It replaces only state and remote files. Ctrl-C stops a running command and discards its changes. Each line runs as one script: the directory, variables, functions and `$?` carry over to the next line, but `set -e` and other shell options do not. Unfinished input such as an open quote, a here-document or a `for` loop without `done` continues on a `>` prompt. `-c 'SCRIPT'` runs one script and exits with its status, and commands piped to standard input run without prompts: `printf 'cd /tmp\nls\n' | go run ./cmd/agentfs-shell`.

In a terminal, the prompt edits lines as Bash does: Left, Right, Home, End, Ctrl-A, Ctrl-E, Alt-B, Alt-F, Ctrl-Left and Ctrl-Right move; Backspace, Delete, Ctrl-D, Ctrl-U, Ctrl-K, Ctrl-W and Alt-D delete, and Ctrl-Y puts back the last deletion; Up and Down, or Ctrl-P and Ctrl-N, recall earlier commands; Ctrl-L clears the screen. A command typed over several lines comes back as one entry, and Up and Down move between its lines. The last 1000 commands, without blank lines, repeats or `:` commands, are saved in `FILE.history` beside the state file, which is created readable only by you. The terminal is in raw mode only while you type a line, so commands run as usual, and `rlwrap` is not needed. Editing is off when `TERM` is `dumb` or unset, or when standard input or output is not a terminal. On macOS, a line typed or pasted while a command is still running is cut at 1024 bytes; at the prompt there is no limit.

Commands read an empty standard input, not the terminal, so at the prompt `grep go` without a file finds nothing and says so on standard error. Pass a file, or give input with a pipe, a here-document or a `<` redirect.

## Workspace and providers

A session can mount multiple repositories at distinct absolute paths such as `/backend` and `/frontend`. Resolve a branch to an immutable commit ID before creating each `vfs.Mount`. Advancing a remote branch leaves existing workspace reads pinned. Directory listings and blob reads fetch data on demand and merge it with the session's edits. Scratch files can live outside repository mounts.

The session state contains the working directory, session variables, mounts, overlays and deletion markers, staged changes, and unpublished commits. It embeds only session-created blobs still referenced by those records. Another worker can reopen the workspace from the same state attachment using the same provider configuration and grants. A state attachment is the protobuf message `agentfs.state.v1.State`, defined in [vfs/internal/statepb/state.proto](vfs/internal/statepb/state.proto), compressed as one Zstandard frame; `vfs.EncodeState` and `vfs.DecodeState` write and read it with [Go protobuf](https://github.com/protocolbuffers/protobuf-go) v1.36.12 (BSD 3-Clause license) and the zstd package of [klauspost/compress](https://github.com/klauspost/compress) v1.20.5 (BSD 3-Clause license, with an MIT-licensed xxhash). Decoding rejects fields the schema does not define, so a worker never drops data it does not understand when it saves the state again. After editing the schema, run `scripts/gen-proto.sh` (it needs `protoc` and `protoc-gen-go` v1.36.12) and commit the generated code.

| Package | API root | Repository identifier |
| --- | --- | --- |
| `scm/github` | Empty selects GitHub.com. For Enterprise Server, supply the API root ending in `/api/v3`. | `owner/repo` |
| `scm/gitlab` | Empty selects GitLab.com. For a self-managed instance, supply the API root ending in `/api/v4`. | Project ID or `namespace/project` |
| `scm/gitea` | Supply the API root including any installation path and `/api/v1`. | `owner/repo` |
| `scm` | In-memory provider for local examples and tests | Host-defined |

Each remote adapter takes an API root, token, and optional HTTP client in its `New` constructor. The following setup uses a GitHub token already obtained by the host for the authorized repository.

```go
provider, err := github.New("", readToken, readClient)
if err != nil {
    return err
}
oid, err := provider.Resolve(ctx, "acme/backend", "main")
if err != nil {
    return err
}
state := vfs.NewState()
state.Mounts["/backend"] = vfs.Mount{
    Provider: "github", Repository: "acme/backend", Commit: oid, Branch: "main",
}
```

For GitHub Enterprise Server, supply the instance's API root. Pass an HTTP client to use an instance-specific transport. For example, the host can load its internal CA into `enterpriseRoots` and use it for TLS verification.

```go
enterpriseClient := &http.Client{Transport: &http.Transport{
    Proxy: http.ProxyFromEnvironment,
    TLSClientConfig: &tls.Config{
        RootCAs:    enterpriseRoots,
        MinVersion: tls.VersionTLS12,
    },
}}
provider, err := github.New("https://git.acme.example/api/v3", readToken, enterpriseClient)
```

For a GitHub App, use `github.NewInstallation` to manage installation tokens with the host's App private key. Select the installation through the actor's current grants. Keep the key on the host and grant the installation access to the intended repositories. GitHub Contents read permission covers workspace reads. Publication requires Contents write permission and must satisfy the remote branch rules.

```go
installation, err := github.NewInstallation(github.InstallationConfig{
    APIBaseURL:     "https://git.acme.example/api/v3",
    GitBaseURL:     "https://git.acme.example",
    AppID:          appID,
    InstallationID: installationID,
    PrivateKeyPEM:  appPrivateKeyPEM,
    Client:         enterpriseClient,
})
if err != nil {
    return err
}
// Configure this only for a repository the actor can publish to.
err = installation.WithInstallationGitHTTP("acme/backend", githttp.Config{
    AuthorName:  "Acme Automation",
    AuthorEmail: "automation@acme.example",
})
```

The installation implements `scm.Provider`. It connects over HTTPS and reuses short-lived installation tokens in memory. Its publication client shares the installation's transport and derives the repository clone URL from the Git base URL.

`scm.NewCache` optionally wraps a provider with a bounded least-recently-used cache of immutable directory entries and blobs. It keys objects by repository, pinned commit, and path within that provider wrapper. Use separate wrappers per provider and authorization scope. Supply an authorization callback that checks the caller's current repository-wide read grant on every lookup, including cache hits. A recursive search walks the effective workspace, so searching a large tree can trigger many remote calls on a cold cache. Workers can discard their caches while preserving session state.

Optional provider interfaces speed up reads. `scm.TreeLister` supplies Git object IDs so `git show` can skip files and subtrees whose IDs and modes match across commits. Leave an ID empty when it is unknown. `scm.EntryLookup` lets the filesystem look up one child without copying a directory listing. `scm.TreeEntryLookup` also returns the child's object ID, so `git switch` and `git checkout` can recognize unchanged open files without reading their contents. Both the object cache and verified archives support these interfaces and count the extra metadata against their cache budgets.

Wrappers that embed `scm.Provider` can forward these methods with `scm.ListTree`, `scm.LookupEntry`, and `scm.LookupTreeEntry`. The last helper falls back to `ListTree` or `LookupEntry`, and all three can use `ReadDir` alone. If a wrapper embeds a concrete provider and restricts access or filters entries in `ReadDir`, it must apply the same rules to any inherited `ListTree`, `LookupEntry`, and `LookupTreeEntry` methods.

Providers can implement `scm.TagLister` to support `git tag`. The GitHub, GitLab, Gitea, and in-memory providers list tags with the commits they point to. They skip tags whose names fail `scm.ValidTagName`, such as names with a leading `-`, C1 control characters or more than 1024 bytes, so one such tag does not hide the others. Checking out a tag needs only `Resolve`, which accepts `refs/heads/<branch>`, `refs/tags/<tag>`, and abbreviated commit IDs. A host wrapper that embeds an `scm.Provider` must forward `Tags`, as `scm.NewCache` and `snapshot.New` do, or `git tag` reports that the provider cannot list tags.

Providers can implement `scm.SearchPreparer` to warm reads for a pinned repository commit. Recursive `grep` and `rg` request preparation as they reach visible directories in a mount, once per provider, repository, and commit per command. Quiet searches and direct file reads continue to fetch on demand. Search reads still account for local edits, unpublished commits, and deletions through the virtual filesystem.

To enable archive-backed preparation, wrap the configured provider with `snapshot.New` from `scm/snapshot` and register the wrapper as the mount provider. Configure `Authorize` to check the caller's current repository-wide read grant and `FetchArchive` to retrieve a gzip-compressed tar for the requested repository and pinned commit. Supply `Archive.TreeID` from authenticated commit metadata independent of the archive. The wrapper verifies the reconstructed tree against that ID before serving it. An honest archive can differ from the commit's tree: it holds a submodule as an empty directory, it leaves out paths that have the `export-ignore` attribute, and it rewrites files that have the `export-subst`, `ident` or `eol` attributes. Supply `Archive.ReadTreeRecursive` to list a whole tree by path in one call, `Archive.ReadTree` to return one Git tree object by ID, and `Archive.ReadBlob` to return a blob by ID. Where the archive alone does not hash to the tree ID, the wrapper lists the commit's tree, which is one request however many directories differ. It reads one by one, up to 32, only the differing directories that a provider's partial listing lacks. It trusts a tree object only for the ID that its entries hash to, and accepts only those three differences. It then lists a submodule as the adapters do, as an entry that is neither a directory nor a regular file, which searches skip. It serves an archived file only if its bytes hash to its blob ID, and reads the files that the archive left out or rewrote by blob ID on demand, one verified request each. More than 256 rewritten files reject the archive. Without `ReadBlob`, and for a left-out directory that the listing does not cover, these reads go through the wrapped provider.

Failed archive retrieval, verification, and size checks fall back to on-demand reads for the whole repository, which can cost one request per file. Set `Config.Rejected` to log or count each fallback with its reason, and `Config.Accepted` to learn how many paths of an accepted archive are read on demand. A pinned commit's archive cannot change, so the wrapper remembers up to 1024 commits whose archives were over a limit or did not match, and does not fetch them again. Failed downloads and lookups are retried by the next search. A rate limit on the download or a tree lookup is not a fallback: the search fails with `scm.ErrRateLimited`, and nothing is remembered. One archive at a time is downloaded and parsed. Verification against tree objects runs outside that lock, with the archive's size reserved in the cache, so one repository's verification does not hold up searches of others. Keep each wrapper scoped to one provider and authorization scope.

The GitHub adapter includes an archive fetcher, which reads tree and blob objects through the Git data API. The GitLab and Gitea adapters have none. For an Enterprise installation with a private CA, provide a download client that trusts the archive server. Use a transport without API credentials for the redirected download. If the installation serves archives on a separate domain, set `ArchiveConfig.RedirectOrigin` to that HTTPS origin.

```go
if err := provider.WithArchiveDownloads(github.ArchiveConfig{DownloadClient: archiveClient}); err != nil {
    return err
}
workspaceProvider := snapshot.New(provider, snapshot.Config{
    Authorize:    checkRepositoryRead,
    FetchArchive: provider.FetchArchive,
    Rejected: func(repo, commit string, reason error) {
        log.Printf("no archive snapshot for %s at %s: %v", repo, commit, reason)
    },
})
```

### Optional shared disk cache

See [recursive search measurements](docs/search-benchmarks.md) for cold, resident and reopened searches compared with native ripgrep.

A Go host can reuse verified snapshots after memory eviction and across sessions, including after restarting with an existing cache directory. Open one cache for the application and close it after all its users have finished. For example, after enabling archive downloads as above, the host can use a 2 GiB budget on a pod's ephemeral filesystem.

```go
cache, err := snapshot.NewDiskCache(cacheDir, 2<<30)
if err != nil {
    return err // or run with a nil Disk
}
defer cache.Close()

scope, err := cache.Scope(tenantID, "https://api.github.com")
if err != nil {
    return err
}
workspaceProvider := snapshot.New(provider, snapshot.Config{
    Disk:         scope,
    Authorize:    checkRepositoryRead,
    FetchArchive: provider.FetchArchive,
    DiskError:    func(err error) { log.Printf("snapshot cache: %v", err) },
})
```

Use trusted, stable security domain and provider identifiers and a repository name that uniquely identifies the repository within that scope. Rotate the scope if identities are reused. Always check the caller's **current** repository-wide grant in `Authorize`, including on hits. Keep credentials and callbacks in separately authorized provider wrappers. Pass only pinned upstream commits to the provider. The cache key includes the scope, repository and commit. A cache hit never grants access.

The host must control the directory and its parents, with exclusive ownership of the `agentfs-snapshots-v1` subdirectory by one cache instance. Share the instance across goroutines. Use separate directories for independent processes. Treat files as confidential plaintext. Never expose the directory to agents, including via an import, host command or shared volume they can access directly. Session overlays, deletions, staging and unpublished commits remain in the private session attachment. Save and restore it independently of the cache.

The first load still uses the archive parser's memory and entry limits. A completed tree is packed into a single file under a hashed name. On-demand blobs must all be verified before publication. Incomplete trees stay in memory. The wrapper can then read an existing pack with just its directory metadata and blob offsets in memory. It checks the manifest against its cache key and each blob against its Git ID. Repository paths and link targets are data inside the pack and never host paths.

Fills for the same key share a download. A rename publishes the finished file, and opening the cache cleans up abandoned writes. The budget covers logical file sizes including staged writes. Eviction skips active disk readers. A full or lost volume, invalid pack or failed write falls back to memory or authorized provider reads. Report cache failures via host callbacks. Pass a context from `vfs.WithReadErrorHandler(ctx, handle)` to observe provider read errors privately. Treat these messages as sensitive. A failed input yields a filesystem diagnostic and search status 2, even when other files produced matches, subject to the native quiet-mode behavior. An empty cache works after a pod replacement with the same session state, grants and upstream access.

### Optional remote writes

The remote adapters read through the provider API. Enable publication for an individual repository with `WithGitHTTP` only when the actor has write access to the target branch. Supply a trusted, matching Smart HTTP clone URL, an HTTP client configured for the Git endpoint's credentials, and an author identity. The adapter uses its pinned API tree reader to build Git objects.

```go
err = provider.WithGitHTTP("acme/backend", githttp.Config{
    CloneURL:    "https://github.com/acme/backend.git",
    Client:      writeClient,
    AuthorName:  "Acme Automation",
    AuthorEmail: "automation@acme.example",
})
```

Keep URLs, credentials, repository names, and mount config under host control. A configured publisher uses Git receive-pack to compare and swap an existing branch from its expected SHA-1 tip. A moved branch causes a conflict. Publication transmits one pending commit at a time, so a multi-commit push can publish a prefix before a later commit fails. Successful commits advance the mount to their published OID and remaining commits stay pending. A retry can recognize its candidate commit at the branch tip, or in verified ancestry when the publisher supports that check. Inspect the remote ref when the outcome remains unclear.

### Upstream rate limits

The GitHub, GitLab, and Gitea adapters, their Git pushes, and GitHub's archive and Actions log downloads honour the rate limits the upstream host announces, so an agent does not see them:

- **GitHub**: a 403 or 429 with `x-ratelimit-remaining: 0` waits until `x-ratelimit-reset` plus one second. A secondary limit waits for `retry-after`, or for at least a minute, doubling, when GitHub names no time. A GraphQL `RATE_LIMITED` error, which GitHub returns with HTTP 200, is handled the same way. Any other 403 is a permission error and is never retried. Writes, including GraphQL mutations, are serialized per credential with at least one second between them.
- **GitLab**: a 429 waits for `Retry-After`, then `RateLimit-Reset`, then backs off exponentially. API and Git over HTTP are limited separately. A 403 is never treated as a rate limit.
- **Gitea, Forgejo, and Codeberg**: these leave limiting to a reverse proxy, which limits by client address, so limits are kept per host. A 429, a 503 with `Retry-After` in seconds or as an HTTP date, and Gitea's QoS 503 wait and retry. The IETF `RateLimit` and `RateLimit-Policy` headers are parsed. A proxy response saying the client is blocked is not retried. An error that is not JSON is reported as a proxy response.
- **Download and Git hosts**: codeload, blob storage, and Git smart HTTP follow the generic `Retry-After` rules, not GitHub's API rules. A rate-limited download asks the API for a fresh redirect after the wait, because signed URLs expire within minutes.

What a provider learns is shared by every provider in the process. Limits are kept per origin, credential, and limit. AgentFS keys them on a keyed hash of the credential, never the token itself, and on the installation ID for GitHub Apps. Once a limit is known to last until a time T, requests on it wait or fail locally until T without contacting the host, as GitHub asks. Requests are capped per host and credential: 10 concurrent for GitHub, 8 for GitLab, and 4 per Gitea host. When a limit's remaining requests run low, requests are spread out until it resets. Idle state is dropped after ten minutes.

A request waits at most a minute and reserves two seconds before its deadline. The shell uses the script deadline (`shell.Engine.MaxDuration`, 30 seconds by default) to decide whether a rate-limit wait fits. A shorter HTTP client deadline still takes precedence. The `timeout` utility can interrupt an allowed wait and return status 124. Writes are resent only after a positive rate-limit response, never after a timeout, a reset connection, or an unclassified 5xx. A push that was refused this way is not reported as unconfirmed. Idempotent GETs retry a 502, 503, or 504 briefly.

A limit that cannot be waited out stops the whole command, and `Service.Exec` and `ExecJSON` return it to the host as an operational error. Test it with `errors.Is(err, scm.ErrRateLimited)`, and read `RetryAt` from the `*scm.RateLimitError`. No receipt is written, so the host can replay the same invocation key after `RetryAt`. As after any interrupted attempt, the replay recognizes remote writes the first attempt made.

## Shell and Git

AgentFS parses shell scripts with mvdan/sh v3.15.0 and validates the entire syntax tree before executing registered Go commands against the virtual workspace. [Upstream source](https://github.com/mvdan/sh/tree/967d10da4ad3279b595dfe8cb514839b2c443314) · [BSD 3-Clause license](https://github.com/mvdan/sh/blob/967d10da4ad3279b595dfe8cb514839b2c443314/LICENSE)

| Commands | Examples and behavior |
| --- | --- |
| `help` | List registered commands. Use `help NAME` for a command's supported form or `help syntax` for control flow and execution limits. |
| `timeout` | `timeout 2s git status \| cat` gives `git status` two seconds. The reader can finish consuming its output. |
| `pwd`, `cd`, `ls`, `tree`, `find` | `ls -la /backend`, `tree -L 2`, `find . -name '*.go'` |
| `cat`, `head`, `tail`, `nl`, `cut`, `grep`, `rg`, `wc`, `sort`, `uniq`, `seq` | `rg --no-ignore -n 'TODO' .`, `cat go.mod \| grep -F postgres`, `find . -name '*.go' \| wc -l` |
| `xargs` | `rg -0 -l TODO . \| xargs -0 -r wc -l` |
| `diff` | `diff -u before.go after.go`, `git show HEAD:main.go \| diff -U5 - main.go` |
| `echo`, `true`, `false`, `exit`, `set`, `export` | Write text (`echo -e` interprets backslash escapes) and control execution. `exit [N]` stops the script. `set -e`, `set -u`, and `set -o pipefail` follow POSIX sh, and any other `set` usage stops the script with status 2. |
| `test`, `[`, `printf`, `read`, `local` | Test values and virtual paths, write formatted text, read a line from standard input, and declare function-local variables. |
| `:`, `break`, `continue`, `return`, `.`, `source` | `:` succeeds. `break [N]` and `continue [N]` control enclosing loops. `return [STATUS]` leaves the current function or sourced file. `. FILE [ARG ...]` and `source FILE [ARG ...]` run a workspace file in the current shell. |
| `mkdir`, `touch`, `tee`, `rm`, `cp`, `mv`, `sed`, `apply_patch` | `mkdir -p /scratch`, `sed -i 's/old/new/g' file.txt`, `apply_patch < /scratch/edit.patch` |
| `gofmt` | `gofmt -d main.go` previews formatting. `gofmt -l -w ./pkg` formats Go files under `pkg` and lists changed paths. |
| `git status`, `git diff`, `git log`, `git show`, `git branch`, `git tag` | Inspect the mount from any directory within it. `git diff` compares the working tree with the index. `git diff --cached` compares the index with HEAD. `git log --oneline -n 5` includes pending commits. `git show HEAD:path/to/file` reads the committed version. `git tag -l 'v1.*' --sort=-v:refname` lists matching tags, newest version first. Output follows Git's defaults: renames are detected, an untracked directory is listed once, `git log` shows each commit's author and date, and a merge commit names its parents. `git show` prints a merge as Git's combined diff (`--cc`), which is empty for a merge without conflict resolutions. |
| `git checkout`, `git switch`, `git add`, `git commit`, `git push` | Check out a branch with `git switch main`, or a tag or commit with `git checkout v1.0` or `git switch --detach 3f2a9c1`, from a clean workspace. Stage snapshots with `git add <path>` or `git add -A`. Save staged content locally with `git commit -m 'Update docs'`, which cleans up whitespace in the message as Git does. Publish pending commits to the checked-out branch with `git push`. |

The shell supports quoting, variables such as `$?`, `$PWD`, and `$$`, tilde expansion from `HOME`, filename globs, pipelines, `&&`, `||`, and brace groups. Redirect descriptors 0, 1, and 2 with `<`, `>`, `>>`, `2>`, `1>>`, `2>&1`, or `>&2`. `/dev/null` reads as empty and discards writes. `cd -` returns to `$OLDPWD`, which persists between calls like the working directory. For a relative directory name, `cd` checks the directories in `CDPATH` in order. An empty component selects the current directory. Assignments before special builtins such as `export`, `set`, and `exit` persist. Assignments before regular commands and functions apply for the duration of the call. Commands in a brace group share redirected file input, so `{ head -n 1; cat; } < file` prints the whole file. An open input descriptor keeps its position and sees in-place writes. After a rename or unlink it still refers to the opened file. Output redirects respect the owner's write bit. Quote a here-document delimiter to preserve its body verbatim. A command without a pipe, here-document or `<` redirect reads the script's standard input, which is empty unless the host sets `shell.Engine.Stdin` to supply each such command's input.

Use `for name in WORD ...; do ...; done`, `while ...; do ...; done`, or `until ...; do ...; done` for loops. `if ...; then ...; elif ...; then ...; else ...; fi` uses the exit status of each condition. `case WORD in PATTERN) ...;; esac` runs the first matching arm.

Use `[ "$i" = 2 ] && break` to stop a loop on a match. `printf 'a\nb\n' | while read -r line; do echo "$line"; done` prints both lines. Use `$((i + 1))` for integer arithmetic, `${NAME:-default}` for a default, and `${#NAME}` for the length of a value. Arithmetic reads numeric variable values. Assign its result with a shell assignment such as `i=$((i + 1))`. `local NAME=value` scopes a variable to the current function call and the functions it invokes.

Use `${file%.go}` to trim a suffix, `${path##*/}` to get a basename, `${text//old/new}` to replace every match, and `${text:offset:length}` to take a substring. `${text^^}` and `${text,,}` change case. In `[[ ... ]]`, string comparisons can use a glob pattern on the right of `==` or `!=`. Use `=~` for an extended regular expression and `&&`, `||`, or `!` to combine tests.

Define a function with `name() { ...; }`. Definitions persist in the session. Each call has its own positional arguments (`$1`, `$#`, `$@`, `$*`), and `for name; do ...; done` iterates over those arguments. `set --` clears the current arguments. Use `$(...)` to substitute stdout with its trailing newlines removed. Quote the substitution to preserve whitespace. Substitutions and individual pipeline stages have their own working directory, variables, shell options, positional arguments, and function definitions. Their virtual filesystem changes are visible to the enclosing script. The last stage supplies the pipeline status by default.

The stages of a pipeline run together, as in a Unix shell, so a reader that has what it wants ends its writers: `git log | head -n 3` requests one page of history, and `seq 1 1000000 | head -n 1` stops at once. The writer then has status 141, as after SIGPIPE, which `set -o pipefail` shows. Stages take turns in a fixed order, so a script behaves the same on every run. The leftmost stage that can run does, until its output pipe is full at 64 KiB or its input pipe is empty, and a shell loop that has written output gives way to its reader after 128 steps. A stage that writes less than a pipe holds therefore finishes before its reader starts.

`. FILE` or `source FILE` runs a shell script from the virtual workspace in the current shell, so the variables, functions, working directory, and shell options it sets persist. The file name is resolved from the current directory, with no `PATH` search. Operands after the file name become its positional arguments until it finishes, and `return [STATUS]` ends it early with that status. The whole file is parsed before any of it runs, so a syntax error runs none of it. The file counts against the script size, step, and nesting limits. As in POSIX sh, `.` stops the script when the file is missing or unreadable, has a syntax error, or is not named. `source` reports the same errors as in bash, with status 1 or 2, and the script continues.

`seq` generates integer sequences with a default step of 1. Use `seq 5 -2 1` for a descending range, `-w` to pad values to equal width, and `-s SEP` to choose a separator.

`timeout [--] DURATION COMMAND [ARG...]` runs a registered utility with its own deadline. As in GNU `timeout`, the duration is a nonnegative number as C's `strtod` reads it, such as `2`, `.5`, `1e3`, `0x10`, or `inf`, in seconds or with the suffix `s`, `m`, `h`, or `d`. Zero disables the local timer. A duration that begins with `-`, such as `-0`, follows `--`. Lookup bypasses shell functions and shell-only builtins. The utility's exit status passes through on completion. Expiry returns 124 silently. Files the command wrote and output it passed on are kept, but a pipeline inside the timed command, such as one in a script that `find -exec .` runs, ends where it is: data in its pipes that the next stage has not had its turn to read is dropped. Invalid usage returns 125, an existing virtual path that cannot be invoked returns 126, and an unknown command returns 127. Registered Go commands observe the deadline through their context. The deadline bounds the timed command's own work, not time while another stage of the pipeline holds control: in `git log | timeout 2 head -n 100`, `head` ends with status 124 only when `git log` hands control back, after a page request that may take longer.

The shell rejects constructs outside its virtual execution policy, including arrays, backticks, standalone parenthesized groups, process substitution, and background jobs.

Quote a redirect target such as `>"$out"` to keep spaces and wildcard characters literal. Bash splits unquoted expansions into fields and expands filename patterns. If the result names zero or multiple paths, the command fails with `ambiguous redirect`. Earlier redirects still take effect.

An input redirect can open a directory. For example, `export X=1 <dir` succeeds when `dir` is a directory because `export` never reads the input. A command that reads from it, such as `cat <dir`, reports `Is a directory`.

Inside a redirected group or function, later commands can read output already written. For example, `{ echo first; seen=$(cat out); } >out; echo "$seen"` prints `first`. Separate output redirects have independent offsets. Duplicating a descriptor with `2>&1` shares its offset. A rename inside one mount preserves the open file. Deleting or replacing the path detaches it, so closing the redirect cannot recreate or overwrite that path. For `find -newer`, the last write determines the modification time. Closing a redirect leaves that time unchanged.

While a utility runs, a partially filled output block can remain in its buffer. For example, `echo x >f; head -n 3 <f >>f` leaves two lines in `f`. With larger inputs, a utility can read back complete blocks it has already written. Use a separate destination to avoid reading the output as input.

On seekable input, `head -n 2` leaves later lines for the next command. `head -n -2` prints all but the final two lines. `grep -m 1` leaves input just after the selected line, even when `-A` prints following context. Pipes and small here-documents can lose bytes read ahead by a command.

Each command implements a subset of the corresponding Unix utility's options. See the [Linux reference](.github/linux-reference/README.md) and [open compatibility bugs](docs/linux-compatibility.md).

Use `sed -i 's/old/new/g' file` to edit a file in place. In this mode, `-` names a file literally called `-` and omitting the file gives status 4. Without `-i`, both `-` and an omitted file select standard input.

`grep` and `sed` read POSIX basic or extended regular expressions (`-E`), including bracket expressions, character classes, intervals, and GNU word anchors (`\<`, `\>`, `\b`). Use `sed 's/old/new/2'` to replace the second match in each pattern space, or `2g` to replace that match and all later ones. Replacements accept GNU case conversion (`\U`, `\L`, `\u`, `\l`, `\E`). `rg` uses ripgrep's syntax, including `\<`, `\>`, `\b` and `\B`. Matching is line-oriented by default. Use `rg --crlf` for CRLF record endings and line anchors. Use `rg -U` for multiline patterns and add `--multiline-dotall` for dots to match newlines. `grep -o` prints each nonempty match on its own line. `rg -o` uses leftmost-first matching. Use `rg -S` for smart case, `rg --count-matches` for occurrence counts and `rg --stats` to include search statistics. Use `rg --json` for JSON Lines with submatch offsets and per-file statistics. Invalid UTF-8 is preserved as base64. Search commands return status 1 for no matches and status 2 for errors such as an invalid pattern. Regex backreferences are unsupported. Use `rg -r '$1' 'id=(\d+)'` to expand captures in the output while leaving the file unchanged. Ripgrep character classes support nested unions, intersection (`&&`), subtraction (`--`) and symmetric difference (`~~`). For example, `rg '[a-z&&[^b]]'` searches for a lowercase ASCII letter other than b.

`grep`, `sed`, and `find` use UTF-8 character classes by default. Use `LC_ALL=C` for C-locale matching. An input containing a NUL byte is binary. `grep` reports `binary file matches` on standard error instead of the matching line. `rg` reports the match in place of the line for a named file or standard input, and skips binary files it finds while walking a directory. `-c`, `-l`, and `-q` work as for text. Use `-a` or `--text` to search binary input as text. Use `rg --mmap` or `--no-mmap` to select mapped or streamed binary detection. Both read the same private workspace bytes. Use `rg --null-data` or `grep -z` to treat NUL as the record separator, keeping embedded newlines. `rg` strips a leading UTF-8 byte-order mark and decodes marked UTF-16 input before binary detection and matching. Use `-E LABEL` for an explicit encoding or `--encoding=none` to search raw bytes, keeping byte-order marks. `grep` keeps the mark, as GNU grep does.

In Unicode mode, `rg` skips malformed bytes when matching a character but preserves them in selected lines. Use `rg --no-unicode -ob '\xFF' file` to find a raw byte and print its offset. A whole-pattern switch such as `rg '(?-u)\xFF' file` also selects byte mode. Input decoding is independent of this switch.

Both tools accept `-e PATTERN` and `-f FILE` in argument order, including `-f -` to read patterns from standard input. Use `grep -r --include='*.go' --exclude-dir=vendor` to filter recursive searches and `grep -I` to skip binary files. Both `grep -L` and `rg --files-without-match` print files without a match. GNU grep bases its exit status on finding a match, while ripgrep bases it on listing a path.

When searching a directory, `rg` skips its own redirected output. For example, `rg TODO . >report` excludes `report` from the search. An explicitly named input and `rg --files` can still include it. GNU `grep` normally diagnoses an input that is also its output, with exceptions for summary modes and match limits of one or zero.

Use `rg --column` for one-based byte columns, `--vimgrep` for one location per match and `--heading` to group output by file. Both tools support `-b` for zero-based byte offsets. Use `rg -M 200` to omit long lines or add `--max-columns-preview` to keep their beginning. Previews preserve Unicode grapheme clusters. Use `--trim` to omit leading ASCII whitespace in displayed lines while keeping the original byte offsets and columns. Customize separators with `--path-separator`, `--field-match-separator` and `--field-context-separator`.

Use `rg --files` to list candidate paths, `-g` or `--iglob` for path overrides, `-t` and `-T` for file types, `--sort path` for deterministic traversal, `-d` for a depth bound, and `--max-filesize 1M` to skip large files encountered during traversal. Use `--sort modified` or `--sortr modified` to order files by workspace modification time. Unchanged Git entries share a baseline time. Use `--passthru` to show nonmatching lines as context. Output is plain by default. Use `--color=always` for ANSI highlighting or `-p` for highlighting with headings and line numbers. Repeat `--colors` to set path, line, column and match styles, for example `rg --color=always --colors match:fg:green TODO`. Use `rg --type-list` to inspect the active file types. For example, `rg --type-add 'config:*.conf' -tconfig timeout .` selects configuration files. Changes made with `--type-add` and `--type-clear` last for one invocation. The built-in file type table is generated from [ripgrep 14.1.1](https://github.com/BurntSushi/ripgrep/tree/14.1.1) (Unlicense or MIT) using `rg --type-list` in the Linux reference image. `grep` and `rg` support `-A`, `-B`, `-C` and `-m` for context lines and per-file match limits.

Recursive `rg` reads ignore rules from the searched directories and their parents. `.rgignore` takes precedence over `.ignore`, which takes precedence over `.gitignore` in a Git repository. As in ripgrep 15, a UTF-8 byte order mark at the start of an ignore file is skipped. Repository rules override `.git/info/exclude` and files passed with `--ignore-file`. Paths named on the command line are always searched. Use `rg --no-ignore -n TODO .` to disable automatic rules. Add `--no-ignore-files` to disable explicit ignore files as well. Use `rg -L` or `grep -R` to follow symbolic links during traversal. These searches detect directory cycles and refuse to cross virtual mounts through a link. Ripgrep reads symlinked ignore files within the same mount. Recursive searches skip hidden paths unless you pass `--hidden`. When an implicit search finds no eligible files, `rg` reports that it searched nothing. The `/dev` directory is reserved for the virtual `/dev/null`.

`find` combines predicates with implicit AND, `-o`, `-not`, and parentheses. For example, `find . -name '*.go' -not -path './vendor/*'` excludes paths under `vendor` from the results. It supports name and path patterns, `-prune`, `-empty`, `-size`, `-newer`, `-print0`, `-exec`, and `-delete`. Pass parentheses and the `-exec` semicolon as quoted operands. `-exec` dispatches registered AgentFS commands. A virtual directory counts as a single 4 KiB block for `-size`, even when empty. Use `-empty` to check whether it has any children.

### Review and edit code

From the root of a mounted repository, inspect the paths, format modified Go files and review the resulting patch.

```sh
set -o pipefail
git diff --name-status -- '*.go' &&
git diff --name-only -z --diff-filter=M -- '*.go' | xargs -0 -r gofmt -w -- &&
git diff -U5 -- '*.go'
```

The `M` filter skips deleted paths. Git prints paths relative to the repository root. Pair `-z` with `xargs -0` to preserve spaces and newlines. The final `--` protects filenames starting with a dash. With `pipefail`, a Git error also fails the pipeline.

To preview changes, use `gofmt -l` in the pipeline to list files or `gofmt -d` to print patches. A difference gives `gofmt -d` status 1, which `xargs` reports as 123. Check diagnostics because a command error can also produce 123.

Use `tee` to save a pipeline's output and keep reading it, as in `rg -n TODO . | tee /tmp/todos | wc -l`. Use `tee -a` to append. An unwritable destination gives status 1, and the other destinations still receive the input. If reading the input fails, `tee` reports the error and keeps the bytes already copied. If a downstream command moves or replaces a destination, `tee` keeps writing to the file it opened. As with redirection, writes stay in the virtual workspace, refuse symbolic links and respect the intermediate file size limit. Appending to existing content or repeating an append destination requires a separate copy. Those copies together are limited to 32 MiB per invocation, or the engine's intermediate limit if larger.

Use `xargs` to pass input to a registered utility in batches. For example, `rg -0 -l -tgo OldName . | xargs -0 -r sed -i 's/OldName/NewName/g' --` replaces text in matching Go files. With `-r` an empty list skips the command. Without `-0`, whitespace, quotes and backslashes separate or protect arguments. An unexpected NUL is an error, so an edit cannot use a truncated filename. `-n N` limits input arguments per invocation and `-I TOKEN` substitutes each input line in the fixed arguments. Each batch is limited to 128 KiB including the command and terminators. The utility receives empty standard input. Arguments are passed directly without shell expansion or evaluation.

Use `nl -ba main.go | sed -n '40,60p'` to review a range with its original line numbers, including blank lines. By default `nl` numbers nonempty body lines. `-w3 -s: -v40` sets the width, separator and starting number. Use `-d ''` to disable logical page delimiters in source files.

Use `rg -n TODO . | cut -d: -f1,2` to extract paths and line numbers from colon-delimited results. `cut -f` defaults to tab-separated fields. Use `-s` to skip undelimited lines, `--complement` to select the remaining fields and `-z` to read and write NUL-terminated records. As in GNU coreutils 9.7, `cut -b` and `cut -c` both count bytes.

For common `awk` tasks, use `grep` or `rg` to filter lines and `cut` or `sed` to extract fields.

Use `diff` to compare two files anywhere in the workspace. Pass `-` for standard input. For a unified patch with stable headers, run `diff -u -L old -L new before.go after.go`. Without labels, headers use logical workspace times. Use `-U N` for N lines of context, `-q` for a brief comparison, `-s` to report identical files, `-N` to treat a missing file as empty, `-a` for binary input as text and `--strip-trailing-cr` to compare CRLF with LF. The exit status is 0 for identical inputs, 1 for differences and 2 for errors. Use `git diff` to review changes in a mounted repository.

Like AgentFS Git patches, `diff` uses a bounded line comparison. Repeated lines can yield different hunks from GNU diff. A heavily rewritten span may appear as one replacement. When either text input exceeds 1,048,576 lines, use `-q` to compare without printing changes. Standard input is limited to 8 MiB or the engine's intermediate limit, whichever is smaller.

Run `gofmt` without operands to format standard input, including Go snippets. Include the package declaration when formatting build constraints. Named files must be complete Go source files. Directory operands recursively select non-hidden `.go` files. The formatter uses the Go standard library bundled with the AgentFS build. It does not invoke a toolchain, resolve imports or run the code. Use `-l` to list files that would change, `-d` to print a unified diff and `-w` to update changed files. `-d` returns 1 when formatting differs. A malformed file remains unchanged and the command reports an error with status 2. Other files are processed independently.

Both source and formatted text are limited to 8 MiB per file or the engine's intermediate limit, whichever is smaller. Before printing, `gofmt` bounds parsing, import sorting and indentation work. It rejects files with more than 524,288 tokens, 256 nested delimiters, 1,024 syntax tree levels or 8 KiB of build constraints. Very large comment blocks, import groups or expression chains can also exceed the work limits. Like redirection, `-w` preserves the file mode and refuses writes through links.

### Repository changes

Use `git diff --name-only` for paths or `--name-status` for paths with change types. Add `--cached` or `--staged` to compare the index with HEAD. Use `--diff-filter=AM` to include additions and modifications or `--diff-filter=d` to exclude deletions. Pass files, directories and quoted globs after `--`. Use `-U0` for a patch without context lines. Both `--quiet` and `--exit-code` return 1 if the selected changes exist and 0 for a clean comparison. Only `--quiet` suppresses output.

`git status` and `git add` honor `.gitignore` files in the mount's working tree, including nested files and negated patterns. Like Git, they skip a UTF-8 byte order mark at the start of a `.gitignore` file. Untracked ignored files are never staged, so `git add -A && git commit` leaves them out. Naming an ignored path in `git add` stages the other paths and exits with status 1. Quote a glob pathspec, as in `git add '*.txt'`, to let Git match paths across the repository. Tracked files stay tracked when a pattern matches them.

`git switch` and `git checkout` preserve private directories and ignored, untracked files when the target in the same repository leaves their paths free. When the last tracked file in the current directory disappears, the directory and its parents stay available for relative reads and writes. A file or symlink blocking the current directory, tracked edits, ordinary untracked files, staged changes or unpublished commits still block the switch. Host calls to `shell.CheckoutBranch`, including `gh pr checkout`, require a clean worktree and a working directory present in the target.

Git patches show abbreviated SHA-1 blob IDs and hunk headings. Diff and show honor `diff`, `-diff`, `!diff` and the `binary` macro in working-tree and staged `.gitattributes` files. The root attributes file can define or override macros with `[attr]name`. An invalid attribute name causes the whole line to be ignored. The embedded commands do not run external drivers. Text patches are limited to 1,048,576 lines per input. Combined patches for merges also limit the sum of parent and result lines across comparisons to 4,194,304. Larger files can still be reviewed with `git diff --name-status` and `git show HEAD:path`.

When resolving an abbreviated commit ID, `git show` checks for a tag with the same name first. If the provider cannot look up tags, use `HEAD` or the full commit ID to read a pending local commit.

Checking out a tag or commit detaches HEAD. `git status` then reports `HEAD detached at v1.0`, and files can be read, edited, staged, and compared. A detached HEAD cannot hold commits in the workspace, so `git commit` and `git push` are refused there. Clear any edits and return with `git switch <branch>`. As in Git, checkout feedback such as `Switched to branch 'main'` goes to standard error, and the branch tracking sentence goes to standard output. Tags are read-only: the workspace lists and checks out existing tags but cannot create or delete them.

`apply_patch` accepts the `*** Begin Patch` and `*** End Patch` format with add, update, and delete directives. Consecutive `@@ context` headers narrow the location of a hunk step by step. An update writes in place, preserving open readers and writers. A move creates a new file and removes the source. An open descriptor keeps the source contents from just before removal. If any step fails, the whole patch rolls back.

For example, edit a file and save a local commit in one tool call.

```sh
cd /backend &&
sed -i 's/old/new/g' README.md &&
git add README.md &&
git commit -m 'Update docs'
```

Run `git push` in a subsequent call when the host grants publication. Unstaged changes remain in the workspace.

### Unix compatibility tests

Run `go test -race -count=1 ./...` with Git, ripgrep, tree, diff, xargs and the Go toolchain's `gofmt` available on `PATH`. The conformance suite runs reviewed commands in temporary directories using the native noninteractive shell. It compares command output, success or failure, diagnostics presence, the final working directory, file contents, types, permissions, and link targets. The same native observation checks a scratch workspace and a repository mount reopened from serialized state. Git tests use disposable local repositories and file-only pushes.

The [Linux cache comparisons](.github/linux-reference/README.md) also check exact exit status and diagnostic text, with separate runs for disabled, cold, reopened and evicted disk snapshots. They exercise the default shell command set and check the working tree after restoring session state. See the [compatibility bug list](docs/linux-compatibility.md) for remaining differences from the pinned tools.

The suite includes all one-, two-, and three-operation sequences over seven file and directory edits, plus seeded search, pipeline, staging, and diff cases. CI runs the suite on macOS with the BSD utilities and on Linux in a pinned image with GNU coreutils, sed, grep and findutils. Run `scripts/linux-test.sh` to use the same Linux image locally. It needs Docker, mounts the checkout read-only, and runs without network access. Individual cases identify platform-specific reference spellings and presentation comparisons, such as padding in `wc`, tree summary lines, and native Git object IDs.

A same-mount `mv` can rename the working directory or an ancestor. Relative file access and restored sessions follow the moved directory. Within the script, Bash caches the old path for `pwd` and logical `cd`. If the old path is gone, `pwd -P` refreshes that cache. Recreating the old path first can leave even `pwd -P` showing the old name. Use `cd -P` to change directories from the physical location. `$PWD` retains its value until `cd` or an assignment. Moving the working directory across mounts, replacing an active directory or deleting one that a shell will return to is refused.

Both `cd -` and `cd -- -` use `OLDPWD`. Use `cd ./-` for a directory literally named `-`. In `f() { local PWD; cd dir; }`, the change leaves `OLDPWD` unset and the next `cd -` fails. With `local PWD=`, the empty value is saved and `cd -` can succeed in the same directory.

The `cp`, `mv`, and `rm` commands roll back multi-operand edits on failure. Recursive copy and move preserve symlinks as entries, including dangling links. New copies use umask 022. A copy to a read-only destination fails unless `cp -f` can recreate it. Text commands and input redirects follow explicitly named symbolic links inside the same virtual mount, up to 40 hops. `ls link/` and `tree link/` list a linked directory in that same mount. A scratch link cannot be used to walk a directory containing other mounts. Resolving a link never accesses the host filesystem. Writes through links remain disabled. Long listings expose virtual modes and names. `touch FILE` creates an empty file or advances its logical modification time without changing its contents. Use `touch -c FILE` to update existing entries only. If one path fails, `touch` reports the error and processes the other paths. `find -newer` compares the recorded order of virtual workspace changes. Untouched Git mount entries and files without a recorded modification, such as those in the initial state, share the oldest baseline.

## GitHub CLI (gh)

`shell/gh` adds a `gh` command with a native, GitHub CLI compatible subset of `gh`. It does not run or embed the `gh` binary. Each command calls the `scm.Forge` capability of the mount's provider (the GitHub adapter implements it). Requests go only to that provider's configured API host through its existing client and credentials. `gh` never starts a process, reads host files or the process environment, or opens a browser, editor, pager or prompt. Register it on the engine that the service uses:

```go
engine := shell.New()
gh.Register(engine, gh.Config{
    // Destructive operations are off by default. Enable each one by name.
    Enable: []string{"pr merge"},
    // Optional: allow -R or URLs for repositories that are not mounted.
    Authorize: func(ctx context.Context, host, repo string) bool { return repo == "acme/docs" },
})
service := &agentfs.Service{Shell: engine /* ... */}
```

| Commands | Behavior |
| --- | --- |
| `gh pr list`, `view`, `diff`, `checks`, `status` | Read pull requests. `gh pr checks` exits 8 while checks are pending and 1 when one fails (0 with `--json`); `--watch` is not supported. `gh pr diff` refuses a diff that contains terminal escape sequences unless you pass `--allow-escape-sequences`, and a diff larger than `Config.MaxOutput`. |
| `gh pr create`, `edit`, `ready`, `comment`, `review` | Allowed by default. Text comes from flags or `--body-file` (a file of the virtual filesystem, or `-` for standard input). `gh pr create` refuses while the mount has unpushed commits, warns about uncommitted changes as gh does, and heads in forks are not supported. |
| `gh pr merge`, `close`, `reopen` | The host must enable each one with `Config.Enable`; `pr merge --admin`, `pr merge --delete-branch` and `pr close --delete-branch` need their own entry. `--auto` is not supported. |
| `gh pr checkout` | Switches the current mount to the pull request's branch, as `git checkout` does. When the mount is already on that branch, it moves a clean mount to the branch's current tip, as gh's `git merge --ff-only` does. Pull requests from forks are refused. |
| `gh issue list`, `view`, `create`, `comment`, `close`, `reopen` | `create` and `comment` are allowed by default. `close` and `reopen` need host enablement; on a pull request number they also need `pr close` or `pr reopen`. |
| `gh repo view`, `gh run list`, `gh run view`, `gh api` | Read-only. `gh run view` shows the run summary, `--job`, `--exit-status`, and `--log` or `--log-failed` when the host enables Actions logs. `gh api` sends GET requests to repository paths only. |
| `gh auth status`, `gh version`, `gh help` | `gh auth status` shows the account and credential type, never the credential. `gh version` reports the GitHub CLI release it follows and that it is AgentFS's native implementation. `gh auth token`, `login`, `logout` and `refresh` are refused. |

`gh` uses the repository mounted at the current directory. `-R [HOST/]OWNER/REPO` (also before the subcommand, as in `gh pr -R OWNER/REPO list`) and pull request or issue URLs can select another mounted repository, or one the host allows with `Config.Authorize`. `Config.ReadOnly` refuses every command that changes GitHub. `--search` queries stay scoped to the repository. They cannot contain `repo:`, `org:`, `user:` or `owner:` qualifiers in any letter case or punctuation, unbalanced quotes or parentheses, or escaped quotes, and results from other repositories are dropped.

Output matches `gh` without a terminal: tab-separated tables without headers, `key:<TAB>value` views, RFC 3339 times, and gh's `--json` field names. As gh's HTTP client does, the GitHub provider replaces control characters in every JSON response with caret notation (`^[`), so titles, bodies and comments cannot drive a terminal. `--jq` evaluates a sandboxed [gojq](https://github.com/itchyny/gojq) v0.12.20 (MIT license). In that sandbox `env` and `$ENV` are empty, and `input`, `inputs`, `debug`, `stderr`, modules and local time zones are unavailable. Evaluation stops with an error when it exceeds its limits on steps, memory, value size, output size, or time (10 seconds). `--template` supports gh's template functions. `color` and `autocolor` print plain text, and `hyperlink` prints only the link text. Templates cannot call themselves recursively, and their loops, output size, table rows and the strings their functions build are bounded. Every other gh command (for example `gh release`, `gh workflow`, `gh search`, `gh issue edit`, `gh run rerun`), `--web`, `--editor`, interactive prompts (a missing `--title` or `--body` fails with gh's non-interactive error), forks, and unknown flags or subcommands fail with a nonzero exit and an error on stderr.

The service records a prepare time and an invocation identity before it runs a command. If a worker retries an invocation, `gh` checks for its earlier writes and does not repeat them. A retried `pr create` that finds the same head and base with a matching title and body reports the existing pull request. A retried `pr create` also finds a pull request it created that a later command of the same script already merged or closed. A retried comment, review or issue matches an identical item by the same account created inside the retry window: from `Config.ClockSkew` (default 5 seconds) before the prepare time until `Config.MaxAttemptDuration` (default 10 minutes) after it. GitHub records times to the second and does not record which invocation wrote an item, so an identical write by the same account inside that window, for example by another session that shares the account, is treated as the earlier attempt's. Edits, ready, review, merge and close first compare the current state, and a retried merge or close that its earlier attempt completed still deletes the branch when asked.

`gh run view --log` and `--log-failed` download Actions logs only after the host calls `WithActionsLogs` on the GitHub provider. GitHub answers a log request with a redirect to a signed storage URL. The provider follows it only to the API origin or a trusted storage origin, which defaults to `*.actions.githubusercontent.com` and `*.blob.core.windows.net` for github.com. It uses a download client that sends no credentials, and errors never include the signed URL. Log output stops at `Config.MaxOutput` with a notice on stderr.

`gh api` sends GET requests only, to `repos/OWNER/REPO/...` paths of authorized repositories. `{owner}`, `{repo}` and `{branch}` expand from the current mount. `--paginate`, `--slurp`, `--jq`, `--template`, `--include` and `--silent` work as in gh. Pagination follows only links within the same repository. `-H` can set only `Accept`, to one of GitHub's media types, and `X-GitHub-Api-Version: 2022-11-28`, the version the provider always sends. With `-X GET`, `-f` and `-F key=value` fields become query parameters as in gh; `-F key=@file` is refused. Other methods, fields without `-X GET` (gh would send them in a POST), `--input`, `--hostname`, GraphQL, absolute URLs and other paths are refused. Redirects are not followed. `--include` shows only an allowlist of response headers, so OAuth scope and token expiration headers stay hidden. JSON responses have control characters replaced with caret notation, as gh does.

Output formats, `--json` field names and help text follow GitHub CLI v2.106.1 (MIT license). The template helpers port go-gh v2.17.1 (MIT license).

## Register the tool and bind session storage

Register `agentfs.ToolName` with `agentfs.ToolDescription`, `agentfs.InputSchema`, and `agentfs.OutputSchema`. Mark the tool as side-effecting and use the host's approval policy for mutations. Set the host's tool result limit to accommodate `MaxOutputBytes` plus any envelope it counts. The handler calls `service.ExecJSON(ctx, scope, requestKey, args)` once per invocation and returns the JSON body and tool error flag. The JSON tool accepts exactly one of `command` and `output_id`. Invalid arguments and unavailable output produce an error object. A nonzero command exit sets the tool error flag and includes the full result metadata and paged output. Operational failures return a Go error. Direct Go callers can use `service.Exec` with an `agentfs.Request`.

1. Authenticate the actor and check session access before calling the service, including output reads and receipt replays. Obtain the stable owner ID for `session.Scope` from the host's persisted session record. Use that ID for every authorized collaborator. Scope provider credentials and operations to the actor's current grants, including branch-specific write grants where applicable. Give every actor access only to the session state and previous output that the host permits that actor to see. Previously captured data can contain repository content after a grant changes.
2. Register `session.StateKind` and `session.OutputKind` as private, server-only immutable attachment types with `session.StateContentType` (`application/zstd`) and `session.OutputContentType` (`application/json`) content respectively. Bind the host's server-side store, metadata lookup, and bounded read to `session.NewPrivateAttachments`. Storage must return vetted objects with stable metadata and reuse identical objects for the same type and entity. The adapter verifies attachment ownership, session entity, kind, integrity, and size. Keep the attachment backing store accessible across workers.
3. Set `Service.Heads` to a durable `session.Heads` implementation and `Service.Attachments` to the private adapter. The head stores the current state attachment ID and starts at zero. `session.NewPostgresHeads(db)` serializes updates across workers with a per-session row lock. Run `Setup` as a migration and leave connections available for attachment operations while an update holds its transaction. `session.NewMemory()` implements both interfaces for in-process use.
4. Set `Service.InitialState` for initial mounts and `Service.Providers` for scoped provider instances. With the default initial state, sessions start at `/` with writable `/scratch` and `/tmp` directories. Use a stable host-generated request key for one logical invocation and reuse it with the same arguments on delivery retries. A committed receipt replays its result without re-executing the command. Reusing the key with different arguments is rejected. Use a fresh key for a new command or output page.
5. Keep the current state attachment reachable and retain output attachments for as long as their IDs can be used, including from replayable receipts. Head updates and receipts commit together. Attachment writes can outlive a failed head transaction, so allow for in-flight writes when collecting unreferenced attachments. Keep receipt retention aligned with the host's retry window.

## Read bounded output

Send one command to get an exit code, `output_id`, and the first page of output.

```json
{"command":"cd /backend && rg --no-ignore -n TODO .","limit":256}
```

When `has_more` is true, use the returned ID to continue reading the same stream. Use `continue_at` if it is present, or use `next_offset`. This example assumes the first page returned offset 256 as its next position.

```json
{"output_id":"41","offset":256,"limit":256}
```

Request a particular stream or its last saved segment by selecting options on the same output ID.

```json
{"output_id":"41","stream":"stderr","tail":true,"limit":256}
```

Streams are `combined` (the default, in write order), `stdout`, or `stderr`. Offsets and limits count raw bytes of the selected stream. Start at offset zero when switching streams. `next_offset` is the exclusive end of the returned bytes. A page with `encoding: "base64"` must be decoded to recover its original bytes. This can occur with binary data or when a page begins or ends inside a UTF-8 character.

`MaxOutputBytes` caps the serialized result, including metadata and JSON escaping. It defaults to 16 KiB with a minimum configurable value of 1 KiB. `MaxCaptureBytes` defaults to 16 MiB across both streams. On overflow, it retains the first half of the budget as a fixed prefix and uses the remaining bytes for a rolling suffix. `total_bytes` counts all bytes in the selected stream, while `captured_bytes` and `discarded_bytes` count the retained and omitted bytes.

When `gap_end` is present, the omitted bytes run from `gap_start` (zero if omitted) up to `gap_end`, exclusive. Each page covers one contiguous range. An offset in a gap advances to the next saved byte or the end of the stream. A combined tail reaches the end of the command's output. A stream-specific tail can end earlier if that stream stopped writing before the saved suffix. In that case, the gap metadata identifies the missing bytes.

`MaxStateBytes` bounds both the compressed session state attachment and its decompressed protobuf encoding. It defaults to 32 MiB and can be at most 1 GiB (`vfs.MaxStateLimit`). A command that would exceed it keeps the previous state and fails with a diagnostic. The shell accepts up to 64 KiB and 4,096 tokens per script. `shell.Engine.MaxIntermediateBytes` caps the output that one pipeline stage passes to the next, command substitutions, and redirected output, defaulting to 8 MiB. A pipe holds at most 64 KiB of it at a time, and at most 256 pipeline stages run at once. `shell.Engine.MaxSteps` and `MaxDuration` default to 100,000 steps and 30 seconds per script across all nested execution. To choose a different step limit, set `MaxSteps` on the engine supplied as `Service.Shell`. The evaluator allows up to 64 nested levels. A limit failure stops the script, retains already applied workspace effects, and returns a nonzero result with a diagnostic. Buffered output may still be pending when a limit is reached, and a later pipeline stage may already have printed what it read before an earlier stage reached the limit. The other stages of that pipeline then end where they are: their contexts are cancelled, and they run no further command and print nothing more.

Registered Go commands must honor context cancellation. In a pipeline, a command's `Stdin` and `Stdout` are pipes to the neighbouring stages, and a read or write hands control to another stage when the pipe is empty or full. A command must therefore use its streams on the goroutine it was called on. A write fails with `shell.ErrBrokenPipe` once the next stage has finished. The shell then ends the command with status 141, so a command that prints its own diagnostics should not print that error. A command that requests pages from a service should call `Call.Flush` before each further request, when it has more to write, and return its error: the later stages then read what the command has written, and the command stops once they have finished.
