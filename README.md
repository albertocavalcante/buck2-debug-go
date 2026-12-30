# buck2-debug-go

[![CI](https://github.com/albertocavalcante/buck2-debug-go/actions/workflows/ci.yml/badge.svg)](https://github.com/albertocavalcante/buck2-debug-go/actions/workflows/ci.yml)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=albertocavalcante_buck2-debug-go&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=albertocavalcante_buck2-debug-go)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=albertocavalcante_buck2-debug-go&metric=coverage)](https://sonarcloud.io/summary/new_code?id=albertocavalcante_buck2-debug-go)
[![Go Reference](https://pkg.go.dev/badge/github.com/albertocavalcante/buck2-debug-go.svg)](https://pkg.go.dev/github.com/albertocavalcante/buck2-debug-go)

Buck2 Starlark DAP attach bridge and debugging utilities for Go, built on [`github.com/albertocavalcante/dap-go`](https://github.com/albertocavalcante/dap-go).

Extracted from [`albertocavalcante/sky`](https://github.com/albertocavalcante/sky) (`internal/cmd/skydap/buck2.go`).

## Features

- **`Bridge`**: Spawns `buck2 starlark debug-attach` and proxies DAP frames losslessly over arbitrary `io.Reader`/`io.Writer` streams (such as stdio):
  - Explicit OS stdout/stderr pipe ownership with bounded drain windows so buffered DAP frames and startup diagnostics are never dropped when `buck2` exits.
  - UTF-8-safe chunked stderr forwarding as DAP `OutputEvent`s (multi-byte runes straddling 4 KiB boundaries are never corrupted to `U+FFFD`), with an optional fallback `io.Writer` (`ClientOutput`).
  - Bounded sliding stderr tail buffer included in error diagnostics when `buck2` fails at startup or exits non-zero.
  - Decoupled `io.Pipe` client stdin bridge so a `buck2` crash ends the session promptly even when an editor keeps inherited stdin open.
  - Bounded graceful shutdown and `cmd.WaitDelay` so descendant processes holding inherited file descriptors cannot hang teardown.
- **`ListenAndServeOnce`**: Binds a single-session TCP listener (with context-driven cancellation via `net.ListenConfig` and `context.AfterFunc`), notifies an optional `onListen` callback, closes the listener immediately on accept, and bridges the connection via `Bridge`.

## Usage

```go
err := buck2debug.Bridge(ctx, buck2debug.AttachConfig{
    Dir:          repoRoot,
    ExtraArgs:    []string{"--isolation-dir=dev"},
    ClientOutput: os.Stderr,
}, os.Stdin, os.Stdout)
```

Or expose a one-shot TCP DAP endpoint:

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

## License

Apache-2.0. See [LICENSE](LICENSE).
