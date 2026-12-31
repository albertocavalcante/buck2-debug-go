# buck2-debug-go

[![CI](https://github.com/albertocavalcante/buck2-debug-go/actions/workflows/ci.yml/badge.svg)](https://github.com/albertocavalcante/buck2-debug-go/actions/workflows/ci.yml)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=albertocavalcante_buck2-debug-go&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=albertocavalcante_buck2-debug-go)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=albertocavalcante_buck2-debug-go&metric=coverage)](https://sonarcloud.io/summary/new_code?id=albertocavalcante_buck2-debug-go)
[![Go Reference](https://pkg.go.dev/badge/github.com/albertocavalcante/buck2-debug-go.svg)](https://pkg.go.dev/github.com/albertocavalcante/buck2-debug-go)

Buck2 Starlark DAP attach bridge and CLI debugging utilities for Go, built on [`github.com/albertocavalcante/dap-go`](https://github.com/albertocavalcante/dap-go).

Extracted from [`albertocavalcante/sky`](https://github.com/albertocavalcante/sky) (`internal/cmd/skydap/buck2.go`).

> [!WARNING]
> Experimental: the API can change. A breakpoint in a BXL script works with Buck2 2026-01-24 on macOS ARM64. The other commands were only checked against Buck2's source.

## How Buck2 Starlark Debugging Works

Unlike Bazel's TCP-port Starlark debugger, Buck2 runs its Starlark DAP server inside the `buckd` daemon:

1. `buck2 starlark debug-attach` connects to `buckd` and speaks DAP over stdin/stdout (only one debugger can attach to a daemon at a time).
2. Two Buck2 invocations share the same `buckd` daemon **if and only if** they share the same `--isolation-dir` (default `v2`, env `BUCK_ISOLATION_DIR`).
3. Once attached, any Starlark evaluation executed against that daemon — rule loading/analysis (`build`, `test`, `run`, `cquery`, `uquery`, `aquery`, `targets`, `ctargets`) or **BXL scripts** (`buck2 bxl`) — is exposed to the DAP client as debugger threads.

## Features

- **`Bridge`**: Spawns `buck2 starlark debug-attach` and proxies DAP frames losslessly over arbitrary `io.Reader`/`io.Writer` streams (such as stdio):
  - Explicit OS stdout/stderr pipe ownership with bounded drain windows so buffered DAP frames and startup diagnostics are never dropped when `buck2` exits.
  - UTF-8-safe chunked stderr forwarding as DAP `OutputEvent`s (multi-byte runes straddling 4 KiB boundaries are never corrupted to `U+FFFD`), with an optional fallback `io.Writer` (`ClientOutput`).
  - Bounded sliding stderr tail buffer included in error diagnostics when `buck2` fails at startup or exits non-zero.
  - Decoupled `io.Pipe` client stdin bridge so a `buck2` crash ends the session promptly even when an editor keeps inherited stdin open.
  - Bounded graceful shutdown and `cmd.WaitDelay` so descendant processes holding inherited file descriptors cannot hang teardown.
- **`ListenAndServeOnce`**: Binds a single-session TCP listener (with context-driven cancellation via `net.ListenConfig` and `context.AfterFunc`), notifies an optional `onListen` callback, closes the listener immediately on accept, and bridges the connection via `Bridge`.
- **Buck2 CLI Options (`CommonOptions`, `TargetConfigOptions`, `ConsoleOptions`, `ConfigOverride`)**:
  - Typed, validated builders for Buck2 universal (`--isolation-dir`, `-v`, `--client-metadata`), buckconfig (ordered `-c` / `--config-file`, `--reuse-current-config`, `--preemptible`, `--exit-when`), Starlark (`--stack`, `--disable-starlark-types`), and event-log flags.
  - Matches Buck2's strict `--isolation-dir` naming rules (including the reserved `._buck2` prefix) and `snake_case` `--client-metadata` keys.
- **BXL Script Debugging (`BXLConfig`, `ParseBXLLabel`)**:
  - Parses and validates BXL function labels (`[cell]//path/file.bxl:function` and relative `path/file.bxl:function`).
  - Builds validated `buck2 bxl` invocations with `--target-platforms`, repeated `-m` modifiers, `-M`/`--materializations`, `--upload-final-artifacts`, `--user-event-log`, `--build-report`, and `-- <BXL INPUT ARGS>...`.
  - `bxlCfg.AttachConfig()` derives a daemon-matched `AttachConfig` (`IsolationDir` + `--reuse-current-config`) so `Bridge` attaches to the exact `buckd` running the BXL script without config-state conflict.
- **Target & Query Command Builders (`CommandConfig`, `CommandKind`)**:
  - Supports `build`, `test`, `run`, `cquery`, `uquery`, `aquery`, `targets`, and `ctargets`, enforcing Buck2's per-command flag matrix (such as `-u`/`--target-universe` only on `build`/`run`/`cquery`, no `--target-platforms` on `uquery`, where Buck2 ignores it, single target on `run`, `--` passthrough on `test`/`run`, and `--keep-going`/`--fail-fast` mutual exclusion).
  - Rejects targets, queries and labels that start with `-` or `@`. Buck2 would read them as flags or argument files, and it runs a Python argument file. `ExtraArgs` are not checked, so do not put untrusted text in them.
  - `cmdCfg.AttachConfig()` derives a daemon-matched `AttachConfig` for `Bridge` or `ListenAndServeOnce`.

## Usage

### Attach DAP Bridge with Structured Options

```go
err := buck2debug.Bridge(ctx, buck2debug.AttachConfig{
    Dir: repoRoot,
    Common: buck2debug.CommonOptions{
        IsolationDir:       "debug",
        ReuseCurrentConfig: true,
    },
    ClientOutput: os.Stderr,
}, os.Stdin, os.Stdout)
```

### Debug a BXL Script Against a Matched Daemon

```go
bxlCfg := buck2debug.BXLConfig{
    Dir:     repoRoot,
    Label:   "//tools/inspect.bxl:main",
    BXLArgs: []string{"--target", "//app:server"},
    TargetConfig: buck2debug.TargetConfigOptions{
        TargetPlatforms: "prelude//platforms:linux-x86_64",
        Modifiers:       []string{"ovr_config//os:linux"},
    },
    Common: buck2debug.CommonOptions{
        IsolationDir: "debug",
        ConfigOverrides: []buck2debug.ConfigOverride{
            buck2debug.ConfigFile("mode/dev"),
            buck2debug.ConfigValue("bxl.debug=true"),
        },
        Stack: true,
    },
}

// Attach `buck2 starlark debug-attach` to the exact same buckd daemon:
attachCfg := bxlCfg.AttachConfig()
attachCfg.ClientOutput = os.Stderr

// Launch the BXL command once the DAP client is attached:
cmd, err := bxlCfg.Command(ctx)
```

### One-Shot TCP DAP Endpoint

```go
err := buck2debug.ListenAndServeOnce(ctx, "127.0.0.1:0", buck2debug.AttachConfig{
    Dir:          repoRoot,
    ClientOutput: os.Stderr,
}, func(addr net.Addr) {
    fmt.Fprintf(os.Stdout, "DAP server listening at: %s\n", addr)
})
```

## Development

```bash
just setup      # install lefthook git hooks
just test-race  # run tests with race detector
just check      # lint-config, fmt-check, vet, lint, test
```

The tests use a stand-in for Buck2. To also debug a script with a real Buck2:

```bash
BUCK2_DEBUG_REAL_BIN="$(command -v buck2)" go test -run Real -v .
```

## License

Apache-2.0. See [LICENSE](LICENSE).
