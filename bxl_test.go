package buck2debug

import (
	"slices"
	"strings"
	"testing"
)

func TestParseBXLLabel(t *testing.T) {
	valid := []struct {
		raw  string
		want BXLLabel
	}{
		{
			raw: "prelude//playground/test.bxl:playground",
			want: BXLLabel{
				Cell:     "prelude",
				Path:     "playground/test.bxl",
				Function: "playground",
			},
		},
		{
			raw: "//tools/inspect.bxl:dump_deps",
			want: BXLLabel{
				Cell:     "",
				Path:     "tools/inspect.bxl",
				Function: "dump_deps",
			},
		},
		{
			raw: "scripts/check.bxl:_private_fn2",
			want: BXLLabel{
				Path:     "scripts/check.bxl",
				Function: "_private_fn2",
				Relative: true,
			},
		},
		{
			raw: "query.bxl:main",
			want: BXLLabel{
				Path:     "query.bxl",
				Function: "main",
				Relative: true,
			},
		},
	}

	for _, tc := range valid {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := ParseBXLLabel(tc.raw)
			if err != nil {
				t.Fatalf("ParseBXLLabel(%q) = %v, want nil", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseBXLLabel(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
			if s := got.String(); s != tc.raw {
				t.Fatalf("String() = %q, want %q", s, tc.raw)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"missing colon", "//tools/inspect.bxl"},
		{"empty function", "//tools/inspect.bxl:"},
		{"bad function starts with digit", "//tools/inspect.bxl:1fn"},
		{"bad function hyphen", "//tools/inspect.bxl:my-fn"},
		{"not bxl extension", "//tools/inspect.bzl:main"},
		{"bare .bxl without stem", "//tools/.bxl:main"},
		{"empty path", "prelude//:main"},
		{"empty relative path", ":main"},
		{"leading slash in path", "prelude///tools/inspect.bxl:main"},
		{"double slash in path", "//tools//inspect.bxl:main"},
		{"dotdot segment", "//tools/../inspect.bxl:main"},
		{"dot segment", "//./inspect.bxl:main"},
		{"backslash", `//tools\inspect.bxl:main`},
		{"whitespace in path", "//tools/my script.bxl:main"},
		{"bad cell whitespace", "my cell//tools/inspect.bxl:main"},
		{"bad cell slash", "a/b//tools/inspect.bxl:main"},
		{"bad cell colon", "a:b//tools/inspect.bxl:main"},
	}

	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if _, err := ParseBXLLabel(tc.raw); err == nil {
				t.Fatalf("ParseBXLLabel(%q) = nil, want error", tc.raw)
			}
		})
	}
}

func TestBXLConfig_ArgsAndCommand(t *testing.T) {
	cfg := BXLConfig{
		Buck2Bin:             "/usr/local/bin/buck2",
		Dir:                  "/repo",
		Label:                "prelude//tools/inspect.bxl:main",
		BXLArgs:              []string{"--target", "//app:bin", "--depth=2"},
		Materializations:     MaterializationsNone,
		UploadFinalArtifacts: UploadFinalArtifactsNever,
		UserEventLog:         "/tmp/user-events.jsonl",
		BuildReport:          "-",
		KeepGoing:            true,
		TargetConfig: TargetConfigOptions{
			TargetPlatforms: "prelude//platforms:linux-x86_64",
			Modifiers: []string{
				"ovr_config//os:linux",
				"ovr_config//cpu:x86_64",
			},
		},
		Common: CommonOptions{
			IsolationDir: "debug",
			Verbose:      "2",
			ConfigOverrides: []ConfigOverride{
				ConfigFile("mode/dev"),
				ConfigValue("bxl.debug=true"),
			},
			Stack: true,
		},
		Console: ConsoleOptions{
			Console:              ConsoleSimple,
			NoInteractiveConsole: true,
		},
		ExtraArgs: []string{"--skip-incompatible-targets"},
	}

	got, err := cfg.Args()
	if err != nil {
		t.Fatalf("Args() = %v, want nil", err)
	}

	want := []string{
		"--isolation-dir=debug",
		"--verbose=2",
		"bxl",
		"--materializations=none",
		"--upload-final-artifacts=never",
		"--user-event-log=/tmp/user-events.jsonl",
		"--build-report=-",
		"--keep-going",
		"--target-platforms=prelude//platforms:linux-x86_64",
		"--modifier=ovr_config//os:linux",
		"--modifier=ovr_config//cpu:x86_64",
		"--config-file=mode/dev",
		"--config=bxl.debug=true",
		"--stack",
		"--console=simple",
		"--no-interactive-console",
		"--skip-incompatible-targets",
		"prelude//tools/inspect.bxl:main",
		"--",
		"--target", "//app:bin", "--depth=2",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Args() =\n  %v\nwant:\n  %v", got, want)
	}

	cmd, err := cfg.Command(t.Context())
	if err != nil {
		t.Fatalf("Command() = %v, want nil", err)
	}
	if cmd.Path != "/usr/local/bin/buck2" {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, "/usr/local/bin/buck2")
	}
	if cmd.Dir != "/repo" {
		t.Fatalf("cmd.Dir = %q, want %q", cmd.Dir, "/repo")
	}
	if !slices.Equal(cmd.Args[1:], want) {
		t.Fatalf("cmd.Args[1:] = %v, want %v", cmd.Args[1:], want)
	}

	attach := cfg.AttachConfig()
	if attach.Buck2Bin != cfg.Buck2Bin || attach.Dir != cfg.Dir {
		t.Fatalf("AttachConfig() bin/dir = %q/%q, want %q/%q", attach.Buck2Bin, attach.Dir, cfg.Buck2Bin, cfg.Dir)
	}
	attachArgs, err := attach.Args()
	if err != nil {
		t.Fatalf("attach.Args() = %v", err)
	}
	wantAttachArgs := []string{
		"--isolation-dir=debug",
		"starlark", "debug-attach",
		"--reuse-current-config",
	}
	if !slices.Equal(attachArgs, wantAttachArgs) {
		t.Fatalf("attach.Args() = %v, want %v", attachArgs, wantAttachArgs)
	}
}

func TestBXLConfig_MinimalNoSeparatorWithoutBXLArgs(t *testing.T) {
	cfg := BXLConfig{
		Label: "//tools/check.bxl:run",
	}
	got, err := cfg.Args()
	if err != nil {
		t.Fatalf("Args() = %v", err)
	}
	want := []string{"bxl", "//tools/check.bxl:run"}
	if !slices.Equal(got, want) {
		t.Fatalf("Args() = %v, want %v", got, want)
	}

	cmd, err := cfg.Command(t.Context())
	if err != nil {
		t.Fatalf("Command() = %v", err)
	}
	if cmd.Args[0] != DefaultBuck2Bin {
		t.Fatalf("cmd.Args[0] = %q, want %q", cmd.Args[0], DefaultBuck2Bin)
	}

	failFastArgs, err := (BXLConfig{
		Label:    "//tools/check.bxl:run",
		FailFast: true,
	}).Args()
	if err != nil {
		t.Fatalf("FailFast Args() = %v", err)
	}
	wantFailFast := []string{"bxl", "--fail-fast", "//tools/check.bxl:run"}
	if !slices.Equal(failFastArgs, wantFailFast) {
		t.Fatalf("FailFast Args() = %v, want %v", failFastArgs, wantFailFast)
	}
}

func TestBXLConfig_ValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		cfg     BXLConfig
		wantSub string
	}{
		{
			name:    "missing label",
			cfg:     BXLConfig{},
			wantSub: "BXL label",
		},
		{
			name: "target universe rejected on bxl",
			cfg: BXLConfig{
				Label:        "//a.bxl:fn",
				TargetConfig: TargetConfigOptions{TargetUniverse: []string{"//app:all"}},
			},
			wantSub: "--target-universe",
		},
		{
			name: "keep-going and fail-fast mutually exclusive",
			cfg: BXLConfig{
				Label:     "//a.bxl:fn",
				KeepGoing: true,
				FailFast:  true,
			},
			wantSub: "mutually exclusive",
		},
		{
			name: "invalid materializations",
			cfg: BXLConfig{
				Label:            "//a.bxl:fn",
				Materializations: "some",
			},
			wantSub: "--materializations",
		},
		{
			name: "invalid upload final artifacts",
			cfg: BXLConfig{
				Label:                "//a.bxl:fn",
				UploadFinalArtifacts: "maybe",
			},
			wantSub: "--upload-final-artifacts",
		},
		{
			name: "blank modifier",
			cfg: BXLConfig{
				Label:        "//a.bxl:fn",
				TargetConfig: TargetConfigOptions{Modifiers: []string{"  "}},
			},
			wantSub: "modifier",
		},
		{
			name: "invalid common isolation dir",
			cfg: BXLConfig{
				Label:  "//a.bxl:fn",
				Common: CommonOptions{IsolationDir: "bad/dir"},
			},
			wantSub: "isolation dir",
		},
		{
			name: "invalid console mode",
			cfg: BXLConfig{
				Label:   "//a.bxl:fn",
				Console: ConsoleOptions{Console: "tty"},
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
