package buck2debug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/albertocavalcante/dap-go/proxy"
)

const (
	// DefaultBuck2Bin is the default Buck2 executable name used when
	// AttachConfig.Buck2Bin is empty.
	DefaultBuck2Bin = "buck2"

	// DefaultGracefulTimeout is the default time Bridge waits for buck2 to
	// exit after closing stdin, and the WaitDelay applied when terminating.
	DefaultGracefulTimeout = 2 * time.Second

	// DefaultStderrDrainWait is the default time Bridge waits to drain
	// buffered stdout frames after child exit and trailing stderr bytes on
	// shutdown.
	DefaultStderrDrainWait = 250 * time.Millisecond

	// DefaultStderrTailBytes is the default maximum number of trailing stderr
	// bytes retained for startup and failure diagnostics.
	DefaultStderrTailBytes = 4 * 1024

	stderrChunkBytes = 4 * 1024
	baseCommandArgs  = 2
)

// AttachConfig configures a Buck2 Starlark DAP attach bridge session.
type AttachConfig struct {
	// Buck2Bin is the path or name of the buck2 executable.
	// Defaults to DefaultBuck2Bin ("buck2").
	Buck2Bin string

	// Dir is the working directory for the buck2 subprocess.
	// If empty, the current working directory is used.
	Dir string

	// Common configures verified Buck2 universal, buckconfig, Starlark, and
	// event-log options passed to `buck2 starlark debug-attach`.
	//
	// In particular, Common.IsolationDir determines which buckd daemon the
	// debugger attaches to (two buck2 invocations share a daemon if and only if
	// their isolation directories match), and Common.ReuseCurrentConfig avoids
	// invalidating or conflicting with the active command's configuration.
	Common CommonOptions

	// ExtraArgs are appended after "starlark debug-attach" and any flags
	// generated from Common.
	ExtraArgs []string

	// GracefulTimeout bounds how long Bridge waits for buck2 to exit cleanly
	// after closing stdin, and how long it waits after killing the subprocess.
	// Defaults to DefaultGracefulTimeout (2s).
	GracefulTimeout time.Duration

	// StderrDrainWait bounds how long Bridge waits for buffered stdout frames
	// after child exit and for trailing stderr bytes during shutdown.
	// Defaults to DefaultStderrDrainWait (250ms).
	StderrDrainWait time.Duration

	// StderrTailBytes is the maximum number of trailing stderr bytes kept for
	// error diagnostics when buck2 fails.
	// Defaults to DefaultStderrTailBytes (4 KiB).
	StderrTailBytes int

	// ClientOutput is an optional fallback writer receiving raw stderr bytes
	// that cannot be forwarded as DAP OutputEvents (for example, if the
	// pre-initialize queue overflows or the client stream is already closed).
	ClientOutput io.Writer
}

func (c AttachConfig) withDefaults() AttachConfig {
	if c.Buck2Bin == "" {
		c.Buck2Bin = DefaultBuck2Bin
	}
	if c.GracefulTimeout <= 0 {
		c.GracefulTimeout = DefaultGracefulTimeout
	}
	if c.StderrDrainWait <= 0 {
		c.StderrDrainWait = DefaultStderrDrainWait
	}
	if c.StderrTailBytes <= 0 {
		c.StderrTailBytes = DefaultStderrTailBytes
	}
	return c
}

// Validate checks that c.Common contains valid Buck2 CLI options.
func (c AttachConfig) Validate() error {
	return c.Common.Validate()
}

// Args validates c and returns the argument slice to pass to the buck2 binary
// for `buck2 [UNIVERSAL OPTIONS] starlark debug-attach [OPTIONS]`.
func (c AttachConfig) Args() ([]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}

	universal := c.Common.universalArgs()
	sub := c.Common.subcommandArgs()
	cmdArgs := make([]string, 0, len(universal)+baseCommandArgs+len(sub)+len(c.ExtraArgs))
	cmdArgs = append(cmdArgs, universal...)
	cmdArgs = append(cmdArgs, "starlark", "debug-attach")
	cmdArgs = append(cmdArgs, sub...)
	cmdArgs = append(cmdArgs, c.ExtraArgs...)
	return cmdArgs, nil
}

// Command builds an *exec.Cmd ready to launch `buck2 starlark debug-attach`.
func (c AttachConfig) Command(ctx context.Context) (*exec.Cmd, error) {
	cfg := c.withDefaults()
	args, err := cfg.Args()
	if err != nil {
		return nil, err
	}

	//nolint:gosec // Buck2Bin and CLI options are caller-supplied configuration.
	cmd := exec.CommandContext(ctx, cfg.Buck2Bin, args...)
	cmd.WaitDelay = cfg.GracefulTimeout
	if cfg.Dir != "" {
		cmd.Dir = cfg.Dir
	}
	return cmd, nil
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (tb *tailBuffer) Write(p []byte) {
	if tb.max <= 0 || len(p) == 0 {
		return
	}
	tb.mu.Lock()
	defer tb.mu.Unlock()
	if len(p) >= tb.max {
		tb.buf = append(tb.buf[:0], p[len(p)-tb.max:]...)
		return
	}
	overflow := len(tb.buf) + len(p) - tb.max
	if overflow > 0 {
		copy(tb.buf, tb.buf[overflow:])
		tb.buf = tb.buf[:len(tb.buf)-overflow]
	}
	tb.buf = append(tb.buf, p...)
}

func (tb *tailBuffer) String() string {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return strings.TrimSpace(string(tb.buf))
}

// ListenAndServeOnce binds a TCP listener on addr, invokes onListen (if
// non-nil) with the bound address, accepts a single DAP client connection,
// immediately closes the listener, and bridges that connection to
// `buck2 starlark debug-attach`.
//
// An invalid cfg is returned at once, before a port is opened. A buck2 program
// that cannot be started is only reported once a client has connected.
//
// If ctx is canceled before a client connects, ListenAndServeOnce returns
// ctx.Err(). Once a connection is accepted, cancellation is handled by Bridge.
func ListenAndServeOnce(ctx context.Context, addr string, cfg AttachConfig, onListen func(net.Addr)) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	stopClose := context.AfterFunc(ctx, func() {
		_ = ln.Close()
	})

	if onListen != nil {
		onListen(ln.Addr())
	}

	conn, err := ln.Accept()
	stopClose()
	_ = ln.Close()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer func() { _ = conn.Close() }()

	return Bridge(ctx, cfg, conn, conn)
}

// Bridge spawns `buck2 starlark debug-attach` (plus cfg.ExtraArgs) and
// bidirectionally proxies DAP frames between clientR/clientW and the buck2
// subprocess's stdin/stdout, forwarding buck2 stderr as UTF-8-safe DAP
// OutputEvents.
//
// Bridge owns stdout and stderr OS pipes explicitly so buffered frames and
// stderr diagnostics can drain before teardown, and decouples clientR through
// an internal io.Pipe so a buck2 failure terminates the session even when an
// inherited client stdin stays open. Returns nil on clean session completion
// or context cancellation.
func Bridge(ctx context.Context, cfg AttachConfig, clientR io.Reader, clientW io.Writer) error {
	if clientR == nil || clientW == nil {
		return errors.New("buck2debug: client reader and writer must not be nil")
	}

	cfg = cfg.withDefaults()

	cmdArgs, err := cfg.Args()
	if err != nil {
		return err
	}

	bridgeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Own stdout and stderr OS pipes explicitly so cmd.Wait never closes our
	// read ends before buffered diagnostic bytes are drained, and so we can
	// monitor direct-child exit concurrently with bridge.Run.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("buck2 stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return fmt.Errorf("buck2 stderr pipe: %w", err)
	}

	//nolint:gosec // Buck2Bin and ExtraArgs are caller-supplied configuration.
	cmd := exec.CommandContext(bridgeCtx, cfg.Buck2Bin, cmdArgs...)
	cmd.WaitDelay = cfg.GracefulTimeout
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if cfg.Dir != "" {
		cmd.Dir = cfg.Dir
	}

	backendIn, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return fmt.Errorf("buck2 stdin pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = backendIn.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return fmt.Errorf("start %s starlark debug-attach: %w", cfg.Buck2Bin, err)
	}
	// Close parent copies of write ends immediately so EOF is observed once the child closes them.
	_ = stdoutW.Close()
	_ = stderrW.Close()
	defer func() {
		_ = stdoutR.Close()
		_ = stderrR.Close()
	}()

	bridge := proxy.New(clientW, backendIn)
	stderrTail := &tailBuffer{max: cfg.StderrTailBytes}

	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		forwardStderrUTF8Safe(stderrR, bridge, stderrTail, cfg.ClientOutput)
	}()

	// Reap the direct child concurrently; if it exits while a descendant still
	// holds stdout open, give buffered frames a brief drain window then cancel.
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	// Closing an inherited stdin does not interrupt a read that is already
	// blocked. The bridge reads from a pipe that it can close, so it ends with
	// buck2. The copy ends with the client's input, at the latest on exit.
	clientPipeR, clientPipeW := io.Pipe()
	go func() {
		_, copyErr := io.Copy(clientPipeW, clientR)
		_ = clientPipeW.CloseWithError(copyErr)
	}()

	runDone := make(chan error, 1)
	go func() {
		runDone <- bridge.Run(bridgeCtx, clientPipeR, stdoutR)
	}()

	var (
		runErr    error
		waitErr   error
		childDone bool
		killed    bool // buck2 was still running when Bridge stopped it
	)

	select {
	case runErr = <-runDone:
	case waitErr = <-waitCh:
		childDone = true
		select {
		case runErr = <-runDone:
		case <-time.After(cfg.StderrDrainWait):
			cancel()
			_ = stdoutR.Close()
			runErr = <-runDone
		}
	}

	_ = backendIn.Close()

	if !childDone {
		select {
		case waitErr = <-waitCh:
		case <-time.After(cfg.GracefulTimeout):
			killed = true
			cancel()
			select {
			case waitErr = <-waitCh:
			case <-time.After(cfg.GracefulTimeout):
			}
		}
	}

	// Give stderr forwarder a bounded moment to drain remaining bytes, then
	// close stderrR so a descendant holding the fd cannot stall shutdown.
	select {
	case <-stderrDone:
	case <-time.After(cfg.StderrDrainWait):
		_ = stderrR.Close()
		select {
		case <-stderrDone:
		case <-time.After(cfg.StderrDrainWait):
		}
	}

	return formatBridgeError(ctx, killed, cfg.Buck2Bin, runErr, waitErr, stderrTail.String())
}

// forwardStderrUTF8Safe reads stderr in bounded chunks while carrying up to 3
// trailing incomplete UTF-8 bytes into the next read so multi-byte characters
// straddling chunk boundaries are never replaced with U+FFFD in JSON output.
func forwardStderrUTF8Safe(r io.Reader, bridge *proxy.Bridge, tail *tailBuffer, fallback io.Writer) {
	buf := make([]byte, stderrChunkBytes+utf8.UTFMax)
	carry := 0
	emit := func(p []byte) {
		if len(p) == 0 {
			return
		}
		tail.Write(p)
		if err := bridge.SendClientOutput("stderr", string(p)); err != nil && fallback != nil {
			_, _ = fallback.Write(p)
		}
	}
	for {
		n, rerr := r.Read(buf[carry : carry+stderrChunkBytes])
		total := carry + n
		if total > 0 {
			validEnd := total
			if rerr == nil {
				validEnd = trimTrailingIncompleteUTF8(buf[:total])
			}
			emit(buf[:validEnd])
			carry = copy(buf, buf[validEnd:total])
		}
		if rerr != nil {
			if carry > 0 {
				emit(buf[:carry])
			}
			return
		}
	}
}

func trimTrailingIncompleteUTF8(p []byte) int {
	// Walk back at most utf8.UTFMax-1 bytes to find a trailing incomplete UTF-8 lead byte.
	limit := min(len(p), utf8.UTFMax-1)
	for back := 1; back <= limit; back++ {
		idx := len(p) - back
		if utf8.RuneStart(p[idx]) {
			if !utf8.FullRune(p[idx:]) {
				return idx
			}
			return len(p)
		}
	}
	return len(p)
}

func formatBridgeError(ctx context.Context, killed bool, buck2Bin string, runErr, waitErr error, tail string) error {
	if ctx.Err() != nil {
		return nil
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		if waitErr != nil && tail != "" {
			return fmt.Errorf("%s starlark debug-attach: %w (%v)\n%s", buck2Bin, waitErr, runErr, tail)
		}
		if tail != "" {
			return fmt.Errorf("%w\n%s", runErr, tail)
		}
		return runErr
	}
	if waitErr != nil && !killed {
		if tail != "" {
			return fmt.Errorf("%s starlark debug-attach: %w\n%s", buck2Bin, waitErr, tail)
		}
		return fmt.Errorf("%s starlark debug-attach: %w", buck2Bin, waitErr)
	}
	return nil
}
