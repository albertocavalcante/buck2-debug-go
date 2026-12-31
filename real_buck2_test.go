package buck2debug

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-dap"
)

// realBuck2Env names a real buck2 to test with. Without it the tests are skipped.
const realBuck2Env = "BUCK2_DEBUG_REAL_BIN"

// realProject makes a small Buck2 project with its own daemon, which is stopped
// when the test ends.
func realProject(t *testing.T) (bin, dir string, common CommonOptions) {
	t.Helper()
	bin = os.Getenv(realBuck2Env)
	if bin == "" {
		t.Skipf("set %s to the path of buck2 to run this test", realBuck2Env)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		".buckroot":           "",
		".buckconfig":         "[repositories]\nroot = .\nprelude = prelude\n",
		"prelude/prelude.bzl": "",
		"prelude/.buckconfig": "",
		"a.bxl":               "def _f(ctx):\n    x = 1\n    y = x + 1\n    ctx.output.print(\"y=\" + str(y))\nf = bxl_main(impl = _f, cli_args = {})\n",
		"@evil.py":            "",
		"evil.py":             "open('ran', 'w').close()\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	common = CommonOptions{IsolationDir: "debugtest"}
	t.Cleanup(func() {
		kill := exec.CommandContext(context.WithoutCancel(t.Context()), bin, "--isolation-dir=debugtest", "kill") //nolint:gosec // The test's own binary path.
		kill.Dir = dir
		if out, err := kill.CombinedOutput(); err != nil {
			t.Errorf("stopping the test daemon: %v\n%s", err, out)
		}
	})
	return bin, dir, common
}

func TestRealBuck2BreakpointInBXL(t *testing.T) {
	bin, dir, common := realProject(t)
	bxl := BXLConfig{Buck2Bin: bin, Dir: dir, Label: "//a.bxl:f", Common: common}

	fromClient, toBridge := io.Pipe()
	fromBridge, toClient := io.Pipe()
	bridgeDone := make(chan error, 1)
	go func() {
		err := Bridge(t.Context(), bxl.AttachConfig(), fromClient, toClient)
		_ = toClient.Close()
		bridgeDone <- err
	}()
	messages := make(chan dap.Message, 100)
	go func() {
		defer close(messages)
		for r := bufio.NewReader(fromBridge); ; {
			msg, err := dap.ReadProtocolMessage(r)
			if err != nil {
				return
			}
			messages <- msg
		}
	}()
	seq := 0
	send := func(command string, build func(dap.Request) dap.Message) {
		t.Helper()
		seq++
		msg := build(dap.Request{ProtocolMessage: dap.ProtocolMessage{Seq: seq, Type: "request"}, Command: command})
		if err := dap.WriteProtocolMessage(toBridge, msg); err != nil {
			t.Fatal(err)
		}
	}

	send("initialize", func(r dap.Request) dap.Message {
		return &dap.InitializeRequest{Request: r, Arguments: dap.InitializeRequestArguments{AdapterID: "buck2", LinesStartAt1: true, ColumnsStartAt1: true, PathFormat: "path"}}
	})
	waitFor[*dap.InitializeResponse](t, messages)
	send("attach", func(r dap.Request) dap.Message { return &dap.AttachRequest{Request: r, Arguments: []byte(`{}`)} })
	waitFor[*dap.AttachResponse](t, messages)
	send("setBreakpoints", func(r dap.Request) dap.Message {
		return &dap.SetBreakpointsRequest{Request: r, Arguments: dap.SetBreakpointsArguments{
			Source: dap.Source{Path: filepath.Join(dir, "a.bxl")}, Breakpoints: []dap.SourceBreakpoint{{Line: 3}},
		}}
	})
	waitFor[*dap.SetBreakpointsResponse](t, messages)
	send("configurationDone", func(r dap.Request) dap.Message { return &dap.ConfigurationDoneRequest{Request: r} })
	waitFor[*dap.ConfigurationDoneResponse](t, messages)

	// A hang must fail the test, not the test process, or the daemon stays alive.
	runCtx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd, err := bxl.Command(runCtx)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	thread := waitFor[*dap.StoppedEvent](t, messages).Body.ThreadId
	send("stackTrace", func(r dap.Request) dap.Message {
		return &dap.StackTraceRequest{Request: r, Arguments: dap.StackTraceArguments{ThreadId: thread}}
	})
	frames := waitFor[*dap.StackTraceResponse](t, messages).Body.StackFrames
	if len(frames) == 0 || frames[0].Line != 3 || frames[0].Source == nil || !strings.HasSuffix(frames[0].Source.Path, "a.bxl") {
		t.Errorf("stopped at %+v, want a.bxl line 3", frames)
	}
	send("continue", func(r dap.Request) dap.Message {
		return &dap.ContinueRequest{Request: r, Arguments: dap.ContinueArguments{ThreadId: thread}}
	})
	if err := cmd.Wait(); err != nil || strings.TrimSpace(stdout.String()) != "y=2" {
		t.Errorf("bxl: %v, stdout %q, stderr %s", err, stdout.String(), stderr.String())
	}

	send("disconnect", func(r dap.Request) dap.Message { return &dap.DisconnectRequest{Request: r} })
	_ = toBridge.Close()
	select {
	case err := <-bridgeDone:
		if err != nil {
			t.Errorf("Bridge: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("Bridge did not end after disconnect")
	}
}

func waitFor[T dap.Message](t *testing.T, messages <-chan dap.Message) T {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		select {
		case msg, ok := <-messages:
			if !ok {
				t.Fatalf("the session ended before %T", *new(T))
			}
			if want, ok := msg.(T); ok {
				return want
			}
			if e, ok := msg.(*dap.ErrorResponse); ok {
				t.Fatalf("buck2 refused %s: %s", e.Command, e.Message)
			}
		case <-timeout:
			t.Fatalf("no %T in time", *new(T))
		}
	}
}

func TestRealBuck2TakesTheOptions(t *testing.T) {
	bin, dir, common := realProject(t)
	common.Verbose = "1"
	common.ClientMetadata = []string{"id=test"}
	common.ConfigOverrides = []ConfigOverride{ConfigValue("a.b=c"), ConfigFile("//@evil.py")}
	common.Preemptible = PreemptibleNever
	common.ExitWhen = ExitWhenNever
	common.Stack = true
	common.EventLog = "@evil.py.json-lines"
	common.WriteBuildID = "id.txt"
	common.CommandReportPath = "@evil.py"
	runCtx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd, err := BXLConfig{
		Buck2Bin: bin, Dir: dir, Label: "//a.bxl:f", Common: common,
		Materializations: MaterializationsNone, UploadFinalArtifacts: UploadFinalArtifactsNever,
		BuildReport: "report.json", FailFast: true, Console: ConsoleOptions{Console: ConsoleSimple},
	}.Command(runCtx)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "y=2") {
		t.Errorf("%q: %v\n%s", cmd.Args, err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("buck2 ran an option value as an argument file")
	}
}
