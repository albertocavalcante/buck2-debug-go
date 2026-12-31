package buck2debug

import (
	"slices"
	"strings"
	"testing"
)

// Buck2 replaces an "@file" argument with the arguments in the file, and runs the
// file if it is a Python script. See expand_argfiles_with_context in Buck2's
// app/buck2_client_ctx/src/argfiles.rs.
func TestPositionalsCannotBecomeFlagsOrArgfiles(t *testing.T) {
	for _, bad := range []string{"@evil.py", "@evil.py#//a", "--flagfile", "--config=a.b=c", "-c", "--", "-"} {
		for name, cfg := range map[string]CommandConfig{
			"target":        {Targets: []string{bad}},
			"second target": {Targets: []string{"//a:a", bad}},
			"run target":    {Kind: CommandRun, Targets: []string{bad}},
			"query":         {Kind: CommandUQuery, Query: bad},
			"query arg":     {Kind: CommandCQuery, Query: "deps(%s)", QueryArgs: []string{bad}},
		} {
			if args, err := cfg.Args(); err == nil {
				t.Errorf("%s %q: Args() = %q, want an error", name, bad, args)
			}
		}
	}
	for _, bad := range []string{"@evil.bxl:f", "@evil.py#//a.bxl:f", "@cell//x.bxl:f", "--config=a.b=c//x.bxl:f"} {
		if args, err := (BXLConfig{Label: bad}).Args(); err == nil {
			t.Errorf("label %q: Args() = %q, want an error", bad, args)
		}
	}
}

func TestOptionValuesStayInsideTheirFlag(t *testing.T) {
	const evil = "@evil.py"
	common := CommonOptions{
		IsolationDir:      evil,
		Verbose:           evil,
		ConfigOverrides:   []ConfigOverride{ConfigFile(evil), ConfigValue(evil + ".b=c")},
		EventLog:          evil,
		WriteBuildID:      evil,
		CommandReportPath: evil,
	}
	target := TargetConfigOptions{TargetPlatforms: evil, Modifiers: []string{evil}}
	universe := target
	universe.TargetUniverse = []string{evil}

	command, err := CommandConfig{Targets: []string{"//a:a"}, BuildReport: evil, TargetConfig: universe, Common: common}.Args()
	if err != nil {
		t.Fatal(err)
	}
	bxl, err := BXLConfig{Label: "//a.bxl:f", UserEventLog: evil, BuildReport: evil, TargetConfig: target, Common: common}.Args()
	if err != nil {
		t.Fatal(err)
	}
	attach, err := AttachConfig{Common: common}.Args()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{command, bxl, attach} {
		if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "@") }) {
			t.Errorf("Buck2 would expand an argument of %q", args)
		}
	}
}

func TestArgsAfterTheSeparatorAreFree(t *testing.T) {
	args, err := CommandConfig{Kind: CommandRun, Targets: []string{"//a:a"}, PassthroughArgs: []string{"@x", "--y"}}.Args()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"run", "//a:a", "--", "@x", "--y"}; !slices.Equal(args, want) {
		t.Fatalf("Args() = %q, want %q", args, want)
	}
}
