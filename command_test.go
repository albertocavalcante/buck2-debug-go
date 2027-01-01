package buck2debug

import (
	"slices"
	"strings"
	"testing"
)

func TestCommandConfig_BuildDefaultAndFull(t *testing.T) {
	cfg := CommandConfig{
		Buck2Bin:             "/opt/buck2",
		Dir:                  "/ws",
		Targets:              []string{"//app:server", "//lib/..."},
		Materializations:     MaterializationsAll,
		UploadFinalArtifacts: UploadFinalArtifactsAlways,
		BuildReport:          "/tmp/build-report.json",
		FailFast:             true,
		TargetConfig: TargetConfigOptions{
			TargetUniverse:  []string{"//app:all", "//tools:all"},
			TargetPlatforms: "prelude//platforms:default",
			Modifiers:       []string{"ovr_config//build_mode:dev"},
		},
		Common: CommonOptions{
			IsolationDir:    "dbg",
			ConfigOverrides: []ConfigOverride{ConfigValue("cxx.opt=0")},
			Stack:           true,
		},
		Console: ConsoleOptions{
			Console: ConsoleSimpleNoTty,
		},
		ExtraArgs: []string{"--show-output"},
	}

	got, err := cfg.Args()
	if err != nil {
		t.Fatalf("Args() = %v", err)
	}
	want := []string{
		"--isolation-dir=dbg",
		"build",
		"--materializations=all",
		"--upload-final-artifacts=always",
		"--build-report=/tmp/build-report.json",
		"--fail-fast",
		"--target-universe=//app:all,//tools:all",
		"--target-platforms=prelude//platforms:default",
		"--modifier=ovr_config//build_mode:dev",
		"--config=cxx.opt=0",
		"--stack",
		"--console=simplenotty",
		"--show-output",
		"//app:server", "//lib/...",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Args() =\n  %v\nwant:\n  %v", got, want)
	}

	cmd, err := cfg.Command(t.Context())
	if err != nil {
		t.Fatalf("Command() = %v", err)
	}
	if cmd.Path != "/opt/buck2" || cmd.Dir != "/ws" {
		t.Fatalf("cmd Path/Dir = %q/%q, want /opt/buck2 and /ws", cmd.Path, cmd.Dir)
	}

	attach := cfg.AttachConfig()
	attachArgs, err := attach.Args()
	if err != nil {
		t.Fatalf("attach.Args() = %v", err)
	}
	wantAttach := []string{"--isolation-dir=dbg", "starlark", "debug-attach", "--reuse-current-config"}
	if !slices.Equal(attachArgs, wantAttach) {
		t.Fatalf("attach.Args() = %v, want %v", attachArgs, wantAttach)
	}
}

func TestCommandConfig_TestAndRunPassthrough(t *testing.T) {
	testCfg := CommandConfig{
		Kind:            CommandTest,
		Targets:         []string{"//pkg:unit_test"},
		PassthroughArgs: []string{"--", "-run", "TestFoo"},
		KeepGoing:       true,
	}
	gotTest, err := testCfg.Args()
	if err != nil {
		t.Fatalf("test Args() = %v", err)
	}
	wantTest := []string{"test", "--keep-going", "//pkg:unit_test", "--", "--", "-run", "TestFoo"}
	if !slices.Equal(gotTest, wantTest) {
		t.Fatalf("test Args() = %v, want %v", gotTest, wantTest)
	}

	runCfg := CommandConfig{
		Kind:            CommandRun,
		Targets:         []string{"//cmd/tool:tool"},
		PassthroughArgs: []string{"--flag", "val"},
		TargetConfig: TargetConfigOptions{
			TargetUniverse: []string{"//cmd/..."},
		},
	}
	gotRun, err := runCfg.Args()
	if err != nil {
		t.Fatalf("run Args() = %v", err)
	}
	wantRun := []string{"run", "--target-universe=//cmd/...", "//cmd/tool:tool", "--", "--flag", "val"}
	if !slices.Equal(gotRun, wantRun) {
		t.Fatalf("run Args() = %v, want %v", gotRun, wantRun)
	}

	defaultCmd, err := (CommandConfig{Targets: []string{"//app:bin"}}).Command(t.Context())
	if err != nil {
		t.Fatalf("default Command() = %v", err)
	}
	if defaultCmd.Args[0] != DefaultBuck2Bin {
		t.Fatalf("defaultCmd.Args[0] = %q, want %q", defaultCmd.Args[0], DefaultBuck2Bin)
	}
}

func TestCommandConfig_QueriesAndTargets(t *testing.T) {
	cqueryCfg := CommandConfig{
		Kind:      CommandCQuery,
		Query:     "deps(%s)",
		QueryArgs: []string{"//app:a", "//app:b"},
		TargetConfig: TargetConfigOptions{
			TargetUniverse:  []string{"//app/..."},
			TargetPlatforms: "//platforms:linux",
			Modifiers:       []string{"//cfg:asan"},
		},
	}
	gotCQuery, err := cqueryCfg.Args()
	if err != nil {
		t.Fatalf("cquery Args() = %v", err)
	}
	wantCQuery := []string{
		"cquery",
		"--target-universe=//app/...",
		"--target-platforms=//platforms:linux",
		"--modifier=//cfg:asan",
		"deps(%s)",
		"//app:a", "//app:b",
	}
	if !slices.Equal(gotCQuery, wantCQuery) {
		t.Fatalf("cquery Args() = %v, want %v", gotCQuery, wantCQuery)
	}

	uqueryCfg := CommandConfig{
		Kind:  CommandUQuery,
		Query: "inputs(//app:bin)",
	}
	gotUQuery, err := uqueryCfg.Args()
	if err != nil {
		t.Fatalf("uquery Args() = %v", err)
	}
	wantUQuery := []string{"uquery", "inputs(//app:bin)"}
	if !slices.Equal(gotUQuery, wantUQuery) {
		t.Fatalf("uquery Args() = %v, want %v", gotUQuery, wantUQuery)
	}
	uqueryCfg.TargetConfig.Modifiers = []string{"//cfg:debug"}
	if _, err := uqueryCfg.Args(); err == nil || !strings.Contains(err.Error(), "--modifier") {
		t.Fatalf("uquery with modifiers: Args() error = %v, want --modifier rejected", err)
	}

	aqueryCfg := CommandConfig{
		Kind:  CommandAQuery,
		Query: "deps(//app:bin)",
		TargetConfig: TargetConfigOptions{
			TargetPlatforms: "//platforms:linux",
		},
	}
	if _, err := aqueryCfg.Args(); err != nil {
		t.Fatalf("aquery Args() = %v", err)
	}

	for _, kind := range []CommandKind{CommandTargets, CommandCTargets} {
		cfg := CommandConfig{
			Kind:      kind,
			Targets:   []string{"//..."},
			KeepGoing: true,
			TargetConfig: TargetConfigOptions{
				TargetPlatforms: "//platforms:default",
			},
		}
		got, err := cfg.Args()
		if err != nil {
			t.Fatalf("%s Args() = %v", kind, err)
		}
		want := []string{string(kind), "--keep-going", "--target-platforms=//platforms:default", "//..."}
		if !slices.Equal(got, want) {
			t.Fatalf("%s Args() = %v, want %v", kind, got, want)
		}
	}
}

func TestCommandConfig_ValidationMatrix(t *testing.T) {
	cases := []struct {
		name    string
		cfg     CommandConfig
		wantSub string
	}{
		{
			name:    "unsupported command kind",
			cfg:     CommandConfig{Kind: "clean", Targets: []string{"//..."}},
			wantSub: "unsupported buck2 command",
		},
		{
			name:    "build missing targets",
			cfg:     CommandConfig{Kind: CommandBuild},
			wantSub: "at least one target",
		},
		{
			name:    "blank target",
			cfg:     CommandConfig{Kind: CommandBuild, Targets: []string{"  "}},
			wantSub: "must not be blank",
		},
		{
			name:    "run requires exactly one target",
			cfg:     CommandConfig{Kind: CommandRun, Targets: []string{"//a:a", "//b:b"}},
			wantSub: "exactly one target",
		},
		{
			name:    "build rejects query",
			cfg:     CommandConfig{Kind: CommandBuild, Targets: []string{"//a:a"}, Query: "deps(//a:a)"},
			wantSub: "does not accept Query",
		},
		{
			name:    "cquery requires query",
			cfg:     CommandConfig{Kind: CommandCQuery},
			wantSub: "requires a non-empty Query",
		},
		{
			name:    "cquery rejects targets",
			cfg:     CommandConfig{Kind: CommandCQuery, Query: "deps(//a:a)", Targets: []string{"//a:a"}},
			wantSub: "uses Query instead of Targets",
		},
		{
			name:    "build rejects passthrough args",
			cfg:     CommandConfig{Kind: CommandBuild, Targets: []string{"//a:a"}, PassthroughArgs: []string{"--x"}},
			wantSub: "does not accept PassthroughArgs",
		},
		{
			name: "uquery rejects target-platforms",
			cfg: CommandConfig{
				Kind:         CommandUQuery,
				Query:        "deps(//a:a)",
				TargetConfig: TargetConfigOptions{TargetPlatforms: "//p:linux"},
			},
			wantSub: "--target-platforms",
		},
		{
			name: "test rejects target-universe",
			cfg: CommandConfig{
				Kind:         CommandTest,
				Targets:      []string{"//a:t"},
				TargetConfig: TargetConfigOptions{TargetUniverse: []string{"//a/..."}},
			},
			wantSub: "--target-universe",
		},
		{
			name: "aquery rejects target-universe",
			cfg: CommandConfig{
				Kind:         CommandAQuery,
				Query:        "deps(//a:a)",
				TargetConfig: TargetConfigOptions{TargetUniverse: []string{"//a/..."}},
			},
			wantSub: "--target-universe",
		},
		{
			name: "targets rejects target-universe",
			cfg: CommandConfig{
				Kind:         CommandTargets,
				Targets:      []string{"//..."},
				TargetConfig: TargetConfigOptions{TargetUniverse: []string{"//a/..."}},
			},
			wantSub: "--target-universe",
		},
		{
			name: "target universe entry with comma rejected",
			cfg: CommandConfig{
				Kind:         CommandBuild,
				Targets:      []string{"//a:a"},
				TargetConfig: TargetConfigOptions{TargetUniverse: []string{"//a:a,//b:b"}},
			},
			wantSub: "invalid --target-universe",
		},
		{
			name: "blank target-platforms rejected",
			cfg: CommandConfig{
				Kind:         CommandBuild,
				Targets:      []string{"//a:a"},
				TargetConfig: TargetConfigOptions{TargetPlatforms: "   "},
			},
			wantSub: "--target-platforms must not be blank",
		},
		{
			name: "test rejects materializations",
			cfg: CommandConfig{
				Kind:             CommandTest,
				Targets:          []string{"//a:t"},
				Materializations: MaterializationsAll,
			},
			wantSub: "--materializations",
		},
		{
			name: "build invalid materializations",
			cfg: CommandConfig{
				Kind:             CommandBuild,
				Targets:          []string{"//a:a"},
				Materializations: "bad",
			},
			wantSub: "invalid --materializations",
		},
		{
			name: "run rejects upload-final-artifacts",
			cfg: CommandConfig{
				Kind:                 CommandRun,
				Targets:              []string{"//a:a"},
				UploadFinalArtifacts: UploadFinalArtifactsNever,
			},
			wantSub: "--upload-final-artifacts",
		},
		{
			name: "build invalid upload-final-artifacts",
			cfg: CommandConfig{
				Kind:                 CommandBuild,
				Targets:              []string{"//a:a"},
				UploadFinalArtifacts: "bad",
			},
			wantSub: "invalid --upload-final-artifacts",
		},
		{
			name: "cquery rejects build-report",
			cfg: CommandConfig{
				Kind:        CommandCQuery,
				Query:       "deps(//a:a)",
				BuildReport: "-",
			},
			wantSub: "--build-report",
		},
		{
			name: "cquery rejects keep-going",
			cfg: CommandConfig{
				Kind:      CommandCQuery,
				Query:     "deps(//a:a)",
				KeepGoing: true,
			},
			wantSub: "--keep-going",
		},
		{
			name: "targets rejects fail-fast",
			cfg: CommandConfig{
				Kind:     CommandTargets,
				Targets:  []string{"//..."},
				FailFast: true,
			},
			wantSub: "--fail-fast",
		},
		{
			name: "build keep-going and fail-fast mutually exclusive",
			cfg: CommandConfig{
				Kind:      CommandBuild,
				Targets:   []string{"//a:a"},
				KeepGoing: true,
				FailFast:  true,
			},
			wantSub: "mutually exclusive",
		},
		{
			name: "invalid common options",
			cfg: CommandConfig{
				Kind:    CommandBuild,
				Targets: []string{"//a:a"},
				Common:  CommonOptions{IsolationDir: "._buck2"},
			},
			wantSub: "reserved",
		},
		{
			name: "invalid console options",
			cfg: CommandConfig{
				Kind:    CommandBuild,
				Targets: []string{"//a:a"},
				Console: ConsoleOptions{Console: "unknown"},
			},
			wantSub: "--console",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.cfg.Args(); err == nil {
				t.Fatalf("Args() = nil, want error containing %q", tc.wantSub)
			} else if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Args() error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if _, err := tc.cfg.Command(t.Context()); err == nil {
				t.Fatal("Command() = nil, want validation error")
			}
		})
	}
}

func TestCommandKind_Capabilities(t *testing.T) {
	if CommandKind("bogus").Valid() {
		t.Fatal("bogus kind reported valid")
	}
	if CommandKind("bogus").SupportsTargetPlatforms() {
		t.Fatal("bogus kind reported SupportsTargetPlatforms")
	}
	if CommandUQuery.SupportsTargetPlatforms() {
		t.Fatal("uquery must not support --target-platforms")
	}
	for _, k := range []CommandKind{CommandBuild, CommandRun, CommandCQuery} {
		if !k.SupportsTargetUniverse() {
			t.Fatalf("%s must support --target-universe", k)
		}
	}
	for _, k := range []CommandKind{CommandTest, CommandUQuery, CommandAQuery, CommandTargets, CommandCTargets} {
		if k.SupportsTargetUniverse() {
			t.Fatalf("%s must not support --target-universe", k)
		}
	}
	for _, k := range []CommandKind{CommandTest, CommandRun} {
		if !k.SupportsPassthroughArgs() {
			t.Fatalf("%s must support passthrough args", k)
		}
	}
	if CommandBuild.SupportsPassthroughArgs() {
		t.Fatal("build must not support passthrough args")
	}
}
