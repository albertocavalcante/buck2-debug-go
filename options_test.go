package buck2debug

import (
	"slices"
	"strings"
	"testing"
)

func TestValidateIsolationDir(t *testing.T) {
	valid := []string{
		"v2",
		"dev",
		".autodeps2",
		"a_z-0.9=~@!+",
		"debug_session-1",
	}
	for _, name := range valid {
		t.Run("valid/"+name, func(t *testing.T) {
			if err := ValidateIsolationDir(name); err != nil {
				t.Fatalf("ValidateIsolationDir(%q) = %v, want nil", name, err)
			}
		})
	}

	invalid := []struct {
		name    string
		input   string
		wantSub string
	}{
		{"empty", "", "must be a directory name"},
		{"dot", ".", "must be a directory name"},
		{"dotdot", "..", "must be a directory name"},
		{"reserved prefix", "._buck2", "reserved"},
		{"reserved prefix suffix", "._buck2_internal", "reserved"},
		{"slash", "a/b", "allowed characters"},
		{"backslash", `a\b`, "allowed characters"},
		{"space", "foo bar", "allowed characters"},
		{"unicode space", "test\u2009run", "allowed characters"},
		{"non-ascii", "café", "allowed characters"},
		{"uppercase", "V2", "allowed characters"},
		{"mixed case", "a_Z-0.9=~@!+", "allowed characters"},
		{"comma", "foo,bar", "allowed characters"},
		{"dollar", "foo$bar", "allowed characters"},
		{"colon", "foo:bar", "allowed characters"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := ValidateIsolationDir(tc.input)
			if err == nil {
				t.Fatalf("ValidateIsolationDir(%q) = nil, want error", tc.input)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("ValidateIsolationDir(%q) = %q, want substring %q", tc.input, err.Error(), tc.wantSub)
			}
		})
	}
}

func TestConfigOverride_ValidateAndArgs(t *testing.T) {
	valid := []struct {
		name     string
		override ConfigOverride
		wantArgs []string
	}{
		{
			name:     "inline value",
			override: ConfigValue("build.foo=bar"),
			wantArgs: []string{"--config=build.foo=bar"},
		},
		{
			name:     "inline unset empty value",
			override: ConfigValue("client.id="),
			wantArgs: []string{"--config=client.id="},
		},
		{
			name:     "inline cell-qualified",
			override: ConfigValue("fbcode//cxx.compiler=clang"),
			wantArgs: []string{"--config=fbcode//cxx.compiler=clang"},
		},
		{
			name:     "inline root-cell-qualified",
			override: ConfigValue("//build.flag=a=b"),
			wantArgs: []string{"--config=//build.flag=a=b"},
		},
		{
			name:     "config file",
			override: ConfigFile("mode/dev"),
			wantArgs: []string{"--config-file=mode/dev"},
		},
		{
			name:     "cell config file",
			override: ConfigFile("fbcode//mode/opt"),
			wantArgs: []string{"--config-file=fbcode//mode/opt"},
		},
	}

	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.override.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			got := tc.override.appendArgs(nil)
			if !slices.Equal(got, tc.wantArgs) {
				t.Fatalf("appendArgs() = %v, want %v", got, tc.wantArgs)
			}
		})
	}

	invalid := []struct {
		name     string
		override ConfigOverride
	}{
		{"empty", ConfigOverride{}},
		{"both set", ConfigOverride{Value: "a.b=c", File: "mode/dev"}},
		{"blank file", ConfigFile("   ")},
		{"missing equals", ConfigValue("section.option")},
		{"missing key", ConfigValue("=value")},
		{"missing dot", ConfigValue("section=value")},
		{"missing section", ConfigValue(".option=value")},
		{"missing option", ConfigValue("section.=value")},
		{"whitespace in key", ConfigValue("sec tion.opt=value")},
		{"whitespace in cell", ConfigValue("bad cell//sec.opt=value")},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := tc.override.Validate(); err == nil {
				t.Fatalf("Validate(%+v) = nil, want error", tc.override)
			}
		})
	}
}

func TestCommonOptions(t *testing.T) {
	opts := CommonOptions{
		IsolationDir: "debug",
		Verbose:      "2,stderr",
		ClientMetadata: []string{
			"id=skydap",
			"session_id=abc-123",
		},
		ConfigOverrides: []ConfigOverride{
			ConfigFile("mode/dev"),
			ConfigValue("build.foo=1"),
			ConfigFile("cell//mode/debug"),
		},
		ReuseCurrentConfig:   true,
		Preemptible:          PreemptibleOnDifferentState,
		ExitWhen:             ExitWhenDifferentState,
		Stack:                true,
		DisableStarlarkTypes: true,
		EventLog:             "/tmp/events.jsonl",
		WriteBuildID:         "/tmp/build-id",
		CommandReportPath:    "/tmp/report.json",
	}

	if err := opts.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	if got := opts.EffectiveIsolationDir(); got != "debug" {
		t.Fatalf("EffectiveIsolationDir() = %q, want %q", got, "debug")
	}

	wantUniversal := []string{
		"--isolation-dir=debug",
		"--verbose=2,stderr",
		"--client-metadata=id=skydap",
		"--client-metadata=session_id=abc-123",
	}
	if got := opts.universalArgs(); !slices.Equal(got, wantUniversal) {
		t.Fatalf("universalArgs() = %v, want %v", got, wantUniversal)
	}

	wantSub := []string{
		"--config-file=mode/dev",
		"--config=build.foo=1",
		"--config-file=cell//mode/debug",
		"--reuse-current-config",
		"--preemptible=ondifferentstate",
		"--exit-when=differentstate",
		"--stack",
		"--disable-starlark-types",
		"--event-log=/tmp/events.jsonl",
		"--write-build-id=/tmp/build-id",
		"--command-report-path=/tmp/report.json",
	}
	if got := opts.subcommandArgs(); !slices.Equal(got, wantSub) {
		t.Fatalf("subcommandArgs() = %v, want %v", got, wantSub)
	}

	attachOpts := opts.DaemonAttachOptions()
	if attachOpts.IsolationDir != "debug" || !attachOpts.ReuseCurrentConfig {
		t.Fatalf("DaemonAttachOptions() = %+v, want IsolationDir=debug and ReuseCurrentConfig=true", attachOpts)
	}
	if len(attachOpts.ConfigOverrides) != 0 {
		t.Fatalf("DaemonAttachOptions() should not copy ConfigOverrides: %+v", attachOpts)
	}
}

func TestCommonOptions_DefaultsAndErrors(t *testing.T) {
	var zero CommonOptions
	t.Setenv("BUCK_ISOLATION_DIR", "ci")
	if got := zero.EffectiveIsolationDir(); got != "ci" {
		t.Fatalf("EffectiveIsolationDir() with BUCK_ISOLATION_DIR = %q, want %q", got, "ci")
	}
	t.Setenv("BUCK_ISOLATION_DIR", "")
	if got := zero.EffectiveIsolationDir(); got != DefaultIsolationDir {
		t.Fatalf("zero.EffectiveIsolationDir() = %q, want %q", got, DefaultIsolationDir)
	}
	if err := zero.Validate(); err != nil {
		t.Fatalf("zero.Validate() = %v, want nil", err)
	}

	cases := []struct {
		name string
		opts CommonOptions
	}{
		{"bad isolation dir", CommonOptions{IsolationDir: "BadDir"}},
		{"blank verbose", CommonOptions{Verbose: "   "}},
		{"client metadata missing eq", CommonOptions{ClientMetadata: []string{"id"}}},
		{"client metadata camelCase key", CommonOptions{ClientMetadata: []string{"sessionId=1"}}},
		{"client metadata leading digit", CommonOptions{ClientMetadata: []string{"1abc=1"}}},
		{"client metadata trailing underscore", CommonOptions{ClientMetadata: []string{"foo_=1"}}},
		{"client metadata double underscore", CommonOptions{ClientMetadata: []string{"foo__bar=1"}}},
		{"client metadata empty key", CommonOptions{ClientMetadata: []string{"=val"}}},
		{"bad config override", CommonOptions{ConfigOverrides: []ConfigOverride{ConfigValue("nope")}}},
		{"bad preemptible", CommonOptions{Preemptible: "sometimes"}},
		{"bad exit-when", CommonOptions{ExitWhen: "busy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.opts.Validate(); err == nil {
				t.Fatalf("Validate(%+v) = nil, want error", tc.opts)
			}
		})
	}
}

func TestEnumValid(t *testing.T) {
	for _, m := range []PreemptibleMode{PreemptibleNever, PreemptibleAlways, PreemptibleOnDifferentState} {
		if !m.Valid() {
			t.Fatalf("PreemptibleMode(%q).Valid() = false", m)
		}
	}
	if PreemptibleMode("invalid").Valid() {
		t.Fatal("invalid PreemptibleMode reported valid")
	}

	for _, m := range []ExitWhenMode{ExitWhenNever, ExitWhenDifferentState, ExitWhenNotIdle} {
		if !m.Valid() {
			t.Fatalf("ExitWhenMode(%q).Valid() = false", m)
		}
	}
	if ExitWhenMode("invalid").Valid() {
		t.Fatal("invalid ExitWhenMode reported valid")
	}

	for _, m := range []ConsoleMode{
		ConsoleAuto, ConsoleNone, ConsoleSimple, ConsoleSimpleNoTty, ConsoleSimpleTty, ConsoleSuper,
	} {
		if !m.Valid() {
			t.Fatalf("ConsoleMode(%q).Valid() = false", m)
		}
	}
	if ConsoleMode("invalid").Valid() {
		t.Fatal("invalid ConsoleMode reported valid")
	}

	for _, m := range []MaterializationMode{MaterializationsAll, MaterializationsNone} {
		if !m.Valid() {
			t.Fatalf("MaterializationMode(%q).Valid() = false", m)
		}
	}
	if MaterializationMode("partial").Valid() {
		t.Fatal("invalid MaterializationMode reported valid")
	}

	for _, m := range []UploadFinalArtifactsMode{UploadFinalArtifactsAlways, UploadFinalArtifactsNever} {
		if !m.Valid() {
			t.Fatalf("UploadFinalArtifactsMode(%q).Valid() = false", m)
		}
	}
	if UploadFinalArtifactsMode("sometimes").Valid() {
		t.Fatal("invalid UploadFinalArtifactsMode reported valid")
	}
}

func TestConsoleOptions(t *testing.T) {
	opts := ConsoleOptions{
		Console:              ConsoleSimple,
		NoInteractiveConsole: true,
	}
	if err := opts.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	want := []string{"--console=simple", "--no-interactive-console"}
	if got := opts.appendArgs(nil); !slices.Equal(got, want) {
		t.Fatalf("appendArgs() = %v, want %v", got, want)
	}

	if err := (ConsoleOptions{Console: "fancy"}).Validate(); err == nil {
		t.Fatal("expected error for invalid console mode")
	}
}
