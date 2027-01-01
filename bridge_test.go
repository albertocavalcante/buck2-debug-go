package buck2debug

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertocavalcante/dap-go/daptest"
	"github.com/albertocavalcante/dap-go/proxy"
	"github.com/albertocavalcante/dap-go/server"
	"github.com/google/go-dap"
)

const (
	helperEnv      = "BUCK2_DEBUG_TEST_HELPER"
	helperModeEnv  = "BUCK2_DEBUG_TEST_HELPER_MODE"
	oversizedBytes = 512 * 1024
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(runFakeBuck2Helper(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type fakeBuck2Adapter struct {
	server.UnimplementedHandler
	args []string
	cwd  string
}

func (f *fakeBuck2Adapter) Initialize(_ context.Context, sess *server.Session, _ *dap.InitializeRequest) (*dap.InitializeResponse, error) {
	sess.Defer(func() {
		_ = sess.SendInitialized()
		_, _ = fmt.Fprintf(os.Stderr, "buck2 post-init args=%s cwd=%s\n", strings.Join(f.args, ","), f.cwd)
	})
	return &dap.InitializeResponse{
		Body: dap.Capabilities{
			SupportsConfigurationDoneRequest: true,
		},
	}, nil
}

func (f *fakeBuck2Adapter) Attach(_ context.Context, _ *server.Session, _ *dap.AttachRequest) (*dap.AttachResponse, error) {
	return &dap.AttachResponse{}, nil
}

func (f *fakeBuck2Adapter) Disconnect(_ context.Context, _ *server.Session, _ *dap.DisconnectRequest) (*dap.DisconnectResponse, error) {
	return &dap.DisconnectResponse{}, nil
}

func hasStarlarkDebugAttach(args []string) bool {
	for i := range len(args) - 1 {
		if args[i] == "starlark" && args[i+1] == "debug-attach" {
			return true
		}
	}
	return false
}

func runFakeBuck2Helper(args []string) int {
	if !hasStarlarkDebugAttach(args) {
		_, _ = fmt.Fprintf(os.Stderr, "unexpected argv: %q\n", args)
		return 2
	}
	cwd, _ := os.Getwd()
	switch os.Getenv(helperModeEnv) {
	case "fail-startup":
		_, _ = fmt.Fprintln(os.Stderr, "buck2 fatal: not inside a buck2 project root")
		return 2
	case "oversized-stderr":
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("X"), 4095))
		_, _ = os.Stderr.WriteString("🚀é")
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("Y"), oversizedBytes))
		_, _ = fmt.Fprintln(os.Stderr, "\nafter-oversized-line")
	case "hang":
		// Ignore stdin EOF and stay alive until killed by context cancellation.
		time.Sleep(time.Hour)
	default:
		// Emit stderr before initialize to verify dap-go/proxy buffers it until after InitializeResponse.
		_, _ = fmt.Fprintln(os.Stderr, "buck2 pre-init daemon connected")
	}
	if err := server.ServeStreams(context.Background(), os.Stdin, os.Stdout, &fakeBuck2Adapter{args: args, cwd: cwd}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper error: %v\n", err)
		return 1
	}
	return 0
}

type pipeRWC struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p *pipeRWC) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeRWC) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeRWC) Close() error {
	rerr := p.r.Close()
	werr := p.w.Close()
	if rerr != nil {
		return rerr
	}
	return werr
}

func TestBridge_StdioAttach(t *testing.T) {
	t.Setenv(helperEnv, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	dir := t.TempDir()
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		realDir = dir
	}

	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var fallback bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- Bridge(ctx, AttachConfig{
			Buck2Bin:     exe,
			Dir:          dir,
			ExtraArgs:    []string{"--isolation-dir=test"},
			ClientOutput: &fallback,
		}, srvIn, srvOut)
		_ = srvOut.Close()
	}()

	c := daptest.NewClient(&pipeRWC{r: cliIn, w: cliOut})
	initResp := c.Initialize(t)
	if !initResp.Body.SupportsConfigurationDoneRequest {
		t.Fatalf("unexpected initialize capabilities: %+v", initResp.Body)
	}

	// Collect events until we see InitializedEvent and both pre-init + post-init stderr OutputEvents.
	var (
		sawInitialized bool
		stderrOut      strings.Builder
	)
	wantPostInit := "buck2 post-init args=starlark,debug-attach,--isolation-dir=test cwd=" + realDir
	for !sawInitialized ||
		!strings.Contains(stderrOut.String(), "buck2 pre-init daemon connected") ||
		!strings.Contains(stderrOut.String(), wantPostInit) {
		msg := c.ReadMessage(t)
		switch m := msg.(type) {
		case *dap.InitializedEvent:
			sawInitialized = true
		case *dap.OutputEvent:
			if m.Body.Category == "stderr" {
				stderrOut.WriteString(m.Body.Output)
			}
		default:
			t.Fatalf("unexpected message during attach handshake: %T %+v", msg, msg)
		}
	}

	attachSeq := c.Send(t, &dap.AttachRequest{
		Request:   dap.Request{Command: "attach"},
		Arguments: []byte(`{}`),
	})
	attachResp := daptest.ExpectType[*dap.AttachResponse](t, c)
	if attachResp.RequestSeq != attachSeq || !attachResp.Success {
		t.Fatalf("unexpected AttachResponse: %+v", attachResp)
	}

	c.Disconnect(t, false)
	_ = cliOut.Close()
	_ = cliIn.Close()

	if err := <-done; err != nil {
		t.Fatalf("Bridge returned error: %v (fallback=%q)", err, fallback.String())
	}
}

func TestListenAndServeOnce_TCP(t *testing.T) {
	t.Setenv(helperEnv, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	addrCh := make(chan string, 1)
	var fallback bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ListenAndServeOnce(ctx, "127.0.0.1:0", AttachConfig{
			Buck2Bin:     exe,
			ClientOutput: &fallback,
		}, func(addr net.Addr) {
			addrCh <- addr.String()
		})
	}()

	addr := <-addrCh
	c := daptest.Dial(t, addr)
	c.Initialize(t)

	// Listener must have been closed immediately after accepting the first client.
	var d net.Dialer
	d.Timeout = 500 * time.Millisecond
	if second, err := d.DialContext(t.Context(), "tcp", addr); err == nil {
		_ = second.Close()
		t.Fatalf("expected second connection to %s to be refused", addr)
	}

	var (
		sawInit     bool
		sawPostInit bool
	)
	for !sawInit || !sawPostInit {
		msg := c.ReadMessage(t)
		switch m := msg.(type) {
		case *dap.InitializedEvent:
			sawInit = true
		case *dap.OutputEvent:
			if strings.Contains(m.Body.Output, "buck2 post-init") {
				sawPostInit = true
			}
		default:
			t.Fatalf("unexpected message before Disconnect: %T %+v", msg, msg)
		}
	}
	c.Disconnect(t, false)

	if err := <-done; err != nil {
		t.Fatalf("ListenAndServeOnce returned error: %v (fallback=%q)", err, fallback.String())
	}
}

func TestListenAndServeOnce_CancelBeforeAccept(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- ListenAndServeOnce(ctx, "127.0.0.1:0", AttachConfig{}, func(net.Addr) {
			close(ready)
		})
	}()

	<-ready
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ListenAndServeOnce error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListenAndServeOnce did not return promptly after context cancel")
	}
}

func TestBridge_OversizedStderrUTF8Safe(t *testing.T) {
	t.Setenv(helperEnv, "1")
	t.Setenv(helperModeEnv, "oversized-stderr")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- Bridge(ctx, AttachConfig{Buck2Bin: exe}, srvIn, srvOut)
		_ = srvOut.Close()
	}()

	c := daptest.NewClient(&pipeRWC{r: cliIn, w: cliOut})
	c.Initialize(t)

	var (
		sawInit     bool
		sawPostInit bool
		stderrOut   strings.Builder
	)
	for !sawInit || !sawPostInit {
		msg := c.ReadMessage(t)
		switch m := msg.(type) {
		case *dap.InitializedEvent:
			sawInit = true
		case *dap.OutputEvent:
			stderrOut.WriteString(m.Body.Output)
			if strings.Contains(m.Body.Output, "buck2 post-init") {
				sawPostInit = true
			}
		default:
			t.Fatalf("unexpected message: %T %+v", msg, msg)
		}
	}
	if !strings.Contains(stderrOut.String(), "🚀é") || strings.ContainsRune(stderrOut.String(), '\uFFFD') {
		t.Fatalf("UTF-8 straddling 4 KiB stderr boundary corrupted")
	}

	c.Disconnect(t, false)
	_ = cliOut.Close()
	_ = cliIn.Close()
	if err := <-done; err != nil {
		t.Fatalf("Bridge exited with error: %v", err)
	}
}

func TestBridge_StartupFailureSurfacesStderrTail(t *testing.T) {
	t.Setenv(helperEnv, "1")
	t.Setenv(helperModeEnv, "fail-startup")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	srvIn, cliOut := io.Pipe()
	defer func() { _ = cliOut.Close() }()
	var stdout bytes.Buffer

	err = Bridge(t.Context(), AttachConfig{Buck2Bin: exe}, srvIn, &stdout)
	if err == nil {
		t.Fatal("expected error when buck2 fails at startup")
	}
	if !strings.Contains(err.Error(), "buck2 fatal: not inside a buck2 project root") {
		t.Fatalf("err = %q, want startup diagnostic tail", err.Error())
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("err = %T (%v), want wrapped *exec.ExitError", err, err)
	}
}

func TestBridge_MissingBinary(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "definitely-no-such-buck2")
	err := Bridge(t.Context(), AttachConfig{Buck2Bin: missing}, strings.NewReader(""), io.Discard)
	if err == nil {
		t.Fatal("expected error for missing buck2 binary")
	}
	if !strings.Contains(err.Error(), "starlark debug-attach") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("err = %q, want binary path and subcommand context", err.Error())
	}
}

func TestBridge_ContextCancelKillsChild(t *testing.T) {
	t.Setenv(helperEnv, "1")
	t.Setenv(helperModeEnv, "hang")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	srvIn, cliOut := io.Pipe()
	defer func() { _ = cliOut.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Bridge(ctx, AttachConfig{
			Buck2Bin:        exe,
			GracefulTimeout: 300 * time.Millisecond,
			StderrDrainWait: 100 * time.Millisecond,
		}, srvIn, io.Discard)
	}()

	// Allow the child process to start, then cancel.
	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Bridge returned error on cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Bridge hung after context cancellation")
	}
}

func TestBridge_NilStreamsRejected(t *testing.T) {
	if err := Bridge(t.Context(), AttachConfig{}, nil, io.Discard); err == nil {
		t.Fatal("expected error when clientR is nil")
	}
	if err := Bridge(t.Context(), AttachConfig{}, strings.NewReader(""), nil); err == nil {
		t.Fatal("expected error when clientW is nil")
	}
}

// inheritedStdin acts like a pipe inherited as stdin: closing it does not
// interrupt a read that is already blocked.
type inheritedStdin struct{ io.Reader }

func (inheritedStdin) Close() error { return nil }

// The editor keeps stdin open until the bridge exits, so a failure of buck2
// must end the session by itself.
func TestBridge_ExitWithOpenStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake buck2 is a shell script")
	}
	for _, tc := range []struct{ name, script string }{
		{"exits", "echo 'no daemon' >&2; exit 3"},
		// The child holds buck2's output open until the bridge closes its input.
		{"leaves a child behind", "exec 3<&0; cat <&3 & echo 'no daemon' >&2; exit 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buck2 := filepath.Join(t.TempDir(), "buck2")
			//nolint:gosec // test helper shell script must be executable.
			if err := os.WriteFile(buck2, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			stdin, editor := io.Pipe()
			var stdout bytes.Buffer
			done := make(chan error, 1)
			go func() {
				done <- Bridge(t.Context(), AttachConfig{Buck2Bin: buck2}, inheritedStdin{stdin}, &stdout)
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second): // only reached when it hangs
				t.Error("Bridge waits for stdin after buck2 exited")
				_ = editor.Close()
				err = <-done
			}
			_ = editor.Close()
			if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "no daemon") {
				t.Errorf("err = %v; want a failure with buck2's status and message", err)
			}
		})
	}
}

func TestTailBuffer(t *testing.T) {
	tb := &tailBuffer{max: 8}
	tb.Write([]byte("hello"))
	if got := tb.String(); got != "hello" {
		t.Fatalf("got %q, want %q", got, "hello")
	}
	tb.Write([]byte(" world! "))
	if got := tb.String(); got != "world!" {
		t.Fatalf("got %q, want %q", got, "world!")
	}
	tb.Write([]byte("0123456789abcdef"))
	if got := tb.String(); got != "89abcdef" {
		t.Fatalf("got %q, want %q", got, "89abcdef")
	}

	zero := &tailBuffer{max: 0}
	zero.Write([]byte("ignored"))
	if got := zero.String(); got != "" {
		t.Fatalf("zero-max tailBuffer got %q, want empty", got)
	}
}

func TestForwardStderrUTF8Safe_FallbackOnQueueFull(t *testing.T) {
	bridge := proxy.New(io.Discard, io.Discard)
	// Fill the pre-initialize startup queue (capacity 256 in dap-go/proxy).
	for range 260 {
		if err := bridge.SendClientOutput("stderr", "seed\n"); err != nil {
			break
		}
	}

	tail := &tailBuffer{max: 64}
	var fallback bytes.Buffer
	forwardStderrUTF8Safe(strings.NewReader("overflow-diagnostic\n"), bridge, tail, &fallback)

	if got := fallback.String(); got != "overflow-diagnostic\n" {
		t.Fatalf("fallback = %q, want %q", got, "overflow-diagnostic\n")
	}
	if got := tail.String(); got != "overflow-diagnostic" {
		t.Fatalf("tail = %q, want %q", got, "overflow-diagnostic")
	}
}

func TestTrimTrailingIncompleteUTF8(t *testing.T) {
	rocket := []byte("🚀") // 4 bytes: F0 9F 9A 80
	eacute := []byte("é") // 2 bytes: C3 A9

	cases := []struct {
		name string
		in   []byte
		want int
	}{
		{"empty", nil, 0},
		{"ascii", []byte("abc"), 3},
		{"complete 4-byte rune", append([]byte("a"), rocket...), 5},
		{"1 of 4 bytes", append([]byte("a"), rocket[:1]...), 1},
		{"2 of 4 bytes", append([]byte("a"), rocket[:2]...), 1},
		{"3 of 4 bytes", append([]byte("a"), rocket[:3]...), 1},
		{"1 of 2 bytes", append([]byte("ab"), eacute[:1]...), 2},
		{"complete 2-byte rune", append([]byte("ab"), eacute...), 4},
		{"orphan continuation bytes", []byte{0x80, 0x80, 0x80}, 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trimTrailingIncompleteUTF8(tc.in); got != tc.want {
				t.Fatalf("trimTrailingIncompleteUTF8(%x) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestAttachConfig_ArgsAndCommand(t *testing.T) {
	cfg := AttachConfig{
		Buck2Bin: "/usr/local/bin/buck2",
		Dir:      "/repo",
		Common: CommonOptions{
			IsolationDir:       "debug",
			Verbose:            "1,stderr",
			ConfigOverrides:    []ConfigOverride{ConfigValue("build.foo=bar")},
			ReuseCurrentConfig: true,
			Preemptible:        PreemptibleNever,
			ExitWhen:           ExitWhenNotIdle,
			Stack:              true,
		},
		ExtraArgs: []string{"--event-log=/tmp/extra.log"},
	}

	got, err := cfg.Args()
	if err != nil {
		t.Fatalf("Args() = %v", err)
	}
	want := []string{
		"--isolation-dir=debug",
		"--verbose=1,stderr",
		"starlark", "debug-attach",
		"--config=build.foo=bar",
		"--reuse-current-config",
		"--preemptible=never",
		"--exit-when=notidle",
		"--stack",
		"--event-log=/tmp/extra.log",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Args() = %v, want %v", got, want)
	}

	cmd, err := cfg.Command(t.Context())
	if err != nil {
		t.Fatalf("Command() = %v", err)
	}
	if cmd.Path != "/usr/local/bin/buck2" || cmd.Dir != "/repo" {
		t.Fatalf("cmd Path/Dir = %q/%q", cmd.Path, cmd.Dir)
	}
	if cmd.WaitDelay != DefaultGracefulTimeout {
		t.Fatalf("cmd.WaitDelay = %v, want %v", cmd.WaitDelay, DefaultGracefulTimeout)
	}
	if !slices.Equal(cmd.Args[1:], want) {
		t.Fatalf("cmd.Args[1:] = %v, want %v", cmd.Args[1:], want)
	}

	if _, err := (AttachConfig{
		Common: CommonOptions{IsolationDir: "InvalidUpper"},
	}).Command(t.Context()); err == nil {
		t.Fatal("Command() = nil, want validation error")
	}
}

func TestBridge_StructuredCommonOptions(t *testing.T) {
	t.Setenv(helperEnv, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- Bridge(ctx, AttachConfig{
			Buck2Bin: exe,
			Common: CommonOptions{
				IsolationDir:       "debug",
				ReuseCurrentConfig: true,
				ConfigOverrides:    []ConfigOverride{ConfigValue("build.foo=bar")},
			},
		}, srvIn, srvOut)
		_ = srvOut.Close()
	}()

	c := daptest.NewClient(&pipeRWC{r: cliIn, w: cliOut})
	c.Initialize(t)

	var (
		sawInit   bool
		stderrOut strings.Builder
	)
	wantArgs := "args=--isolation-dir=debug,starlark,debug-attach,--config=build.foo=bar,--reuse-current-config"
	for !sawInit || !strings.Contains(stderrOut.String(), " cwd=") {
		msg := c.ReadMessage(t)
		switch m := msg.(type) {
		case *dap.InitializedEvent:
			sawInit = true
		case *dap.OutputEvent:
			stderrOut.WriteString(m.Body.Output)
		default:
			t.Fatalf("unexpected message: %T %+v", msg, msg)
		}
	}

	if !strings.Contains(stderrOut.String(), wantArgs) {
		t.Fatalf("stderr = %q, want %q", stderrOut.String(), wantArgs)
	}

	c.Disconnect(t, false)
	_ = cliOut.Close()
	_ = cliIn.Close()
	if err := <-done; err != nil {
		t.Fatalf("Bridge returned error: %v", err)
	}
}

func TestBridge_InvalidCommonOptionsRejected(t *testing.T) {
	err := Bridge(t.Context(), AttachConfig{
		Common: CommonOptions{IsolationDir: "InvalidUpper"},
	}, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "invalid isolation dir") {
		t.Fatalf("Bridge err = %v, want invalid isolation dir error", err)
	}
}

func TestListenAndServeOnce_InvalidConfigOpensNoPort(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	cfg := AttachConfig{Common: CommonOptions{IsolationDir: "Bad Dir"}}
	err := ListenAndServeOnce(ctx, "127.0.0.1:0", cfg, func(net.Addr) {
		t.Error("onListen called for an invalid config")
		cancel()
	})
	if want := cfg.Validate(); want == nil || err == nil || err.Error() != want.Error() {
		t.Fatalf("ListenAndServeOnce error = %v, want %v", err, want)
	}
}
