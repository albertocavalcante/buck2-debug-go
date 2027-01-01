package buck2debug

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

// CommandKind identifies a Buck2 subcommand that evaluates Starlark (build
// files, `.bzl` extensions, rule implementations, transitions, or queries)
// inside buckd and can therefore be debugged with `buck2 starlark debug-attach`.
type CommandKind string

const (
	CommandBuild    CommandKind = "build"
	CommandTest     CommandKind = "test"
	CommandRun      CommandKind = "run"
	CommandCQuery   CommandKind = "cquery"
	CommandUQuery   CommandKind = "uquery"
	CommandAQuery   CommandKind = "aquery"
	CommandTargets  CommandKind = "targets"
	CommandCTargets CommandKind = "ctargets"
)

// Valid reports whether k is a supported Buck2 command kind.
func (k CommandKind) Valid() bool {
	switch k {
	case CommandBuild, CommandTest, CommandRun,
		CommandCQuery, CommandUQuery, CommandAQuery,
		CommandTargets, CommandCTargets:
		return true
	default:
		return false
	}
}

// IsQuery reports whether k is a Buck2 query command (`cquery`, `uquery`, or
// `aquery`) that takes a query expression rather than target patterns.
func (k CommandKind) IsQuery() bool {
	switch k {
	case CommandCQuery, CommandUQuery, CommandAQuery:
		return true
	default:
		return false
	}
}

// SupportsTargetPlatforms reports whether `--target-platforms` has an effect on k.
// `uquery` works on the unconfigured target graph: Buck2 takes the flag there, but
// ignores it, so this package rejects it. The same holds for modifiers, which
// are accepted on the same commands.
func (k CommandKind) SupportsTargetPlatforms() bool {
	return k.Valid() && k != CommandUQuery
}

// SupportsTargetUniverse reports whether Buck2 accepts `-u`/`--target-universe`
// on k (`build`, `run`, and `cquery`).
func (k CommandKind) SupportsTargetUniverse() bool {
	switch k {
	case CommandBuild, CommandRun, CommandCQuery:
		return true
	default:
		return false
	}
}

// SupportsPassthroughArgs reports whether k accepts trailing `-- <ARGS>...`
// arguments (`test` executor args or `run` target args).
func (k CommandKind) SupportsPassthroughArgs() bool {
	return k == CommandTest || k == CommandRun
}

func (k CommandKind) supportsBuildReport() bool {
	return k == CommandBuild || k == CommandTest || k == CommandRun
}

func (k CommandKind) supportsKeepGoing() bool {
	switch k {
	case CommandBuild, CommandTest, CommandRun, CommandTargets, CommandCTargets:
		return true
	default:
		return false
	}
}

func (k CommandKind) supportsFailFast() bool {
	return k == CommandBuild || k == CommandTest || k == CommandRun
}

// CommandConfig configures a target-based or query-based Buck2 CLI invocation
// (`build`, `test`, `run`, `cquery`, `uquery`, `aquery`, `targets`, `ctargets`)
// to trigger Starlark evaluation while `buck2 starlark debug-attach` is active.
type CommandConfig struct {
	// Buck2Bin is the path or name of the buck2 executable.
	// Defaults to DefaultBuck2Bin ("buck2").
	Buck2Bin string

	// Dir is the working directory for the buck2 subprocess.
	Dir string

	// Kind selects the Buck2 subcommand. Defaults to CommandBuild ("build").
	Kind CommandKind

	// Targets specifies target patterns for non-query commands (`build`, `test`,
	// `run`, `targets`, `ctargets`). `run` requires exactly one target.
	Targets []string

	// Query is the query expression for query commands (`cquery`, `uquery`,
	// `aquery`).
	Query string

	// QueryArgs are multi-query literal arguments for `%s` / `%Ss` placeholders
	// in Query. Allowed only for query commands.
	QueryArgs []string

	// PassthroughArgs are appended after `--` for commands that accept trailing
	// arguments (`test` executor args or `run` target args).
	PassthroughArgs []string

	// Materializations controls `-M` / `--materializations` (only on `build`).
	Materializations MaterializationMode

	// UploadFinalArtifacts controls `--upload-final-artifacts` (only on `build`).
	UploadFinalArtifacts UploadFinalArtifactsMode

	// BuildReport writes a build report (`--build-report`; `build`, `test`, `run`).
	BuildReport string

	// KeepGoing passes `--keep-going` (`build`, `test`, `run`, `targets`, `ctargets`).
	KeepGoing bool

	// FailFast passes `--fail-fast` (`build`, `test`, `run`; mutually exclusive
	// with KeepGoing).
	FailFast bool

	// TargetConfig configures `--target-platforms`, `-m` modifiers, and `-u`
	// target universe according to Kind's supported flag matrix.
	TargetConfig TargetConfigOptions

	// Common configures universal, buckconfig, Starlark, and event-log options.
	Common CommonOptions

	// Console configures `--console` and `--no-interactive-console`.
	Console ConsoleOptions

	// ExtraArgs are appended after structured subcommand flags and before
	// positional targets or query arguments. They are not checked: Buck2 expands
	// "@file" and "--flagfile file". Write a flag with a value as "--flag=value",
	// because some flags, such as "--include", also take the targets that follow.
	ExtraArgs []string
}

func (c CommandConfig) effectiveKind() CommandKind {
	if c.Kind == "" {
		return CommandBuild
	}
	return c.Kind
}

func (c CommandConfig) buck2Bin() string {
	if c.Buck2Bin == "" {
		return DefaultBuck2Bin
	}
	return c.Buck2Bin
}

// Validate checks that c defines a valid Buck2 CLI invocation for its Kind.
func (c CommandConfig) Validate() error {
	kind := c.effectiveKind()
	if !kind.Valid() {
		return fmt.Errorf("buck2debug: unsupported buck2 command %q", kind)
	}

	if err := c.validatePositionals(kind); err != nil {
		return err
	}
	if err := c.validateCommandFlags(kind); err != nil {
		return err
	}
	if err := c.TargetConfig.validate(string(kind), kind.SupportsTargetPlatforms(), kind.SupportsTargetUniverse()); err != nil {
		return err
	}
	if err := c.Common.Validate(); err != nil {
		return err
	}
	return c.Console.Validate()
}

func (c CommandConfig) validatePositionals(kind CommandKind) error {
	if kind.IsQuery() {
		if strings.TrimSpace(c.Query) == "" {
			return fmt.Errorf("buck2debug: %s requires a non-empty Query", kind)
		}
		if len(c.Targets) > 0 {
			return fmt.Errorf("buck2debug: %s uses Query instead of Targets", kind)
		}
	} else {
		if c.Query != "" || len(c.QueryArgs) > 0 {
			return fmt.Errorf("buck2debug: %s does not accept Query or QueryArgs", kind)
		}
		if len(c.Targets) == 0 {
			return fmt.Errorf("buck2debug: %s requires at least one target", kind)
		}
		if kind == CommandRun && len(c.Targets) != 1 {
			return fmt.Errorf("buck2debug: run requires exactly one target, got %d", len(c.Targets))
		}
		for _, target := range c.Targets {
			if strings.TrimSpace(target) == "" {
				return fmt.Errorf("buck2debug: %s target must not be blank", kind)
			}
		}
	}

	for _, arg := range slices.Concat(c.Targets, []string{c.Query}, c.QueryArgs) {
		if err := validatePositional(arg); err != nil {
			return err
		}
	}

	if len(c.PassthroughArgs) > 0 && !kind.SupportsPassthroughArgs() {
		return fmt.Errorf("buck2debug: %s does not accept PassthroughArgs", kind)
	}
	return nil
}

func (c CommandConfig) validateCommandFlags(kind CommandKind) error {
	if c.Materializations != "" {
		if kind != CommandBuild {
			return fmt.Errorf("buck2debug: %s does not accept --materializations", kind)
		}
		if !c.Materializations.Valid() {
			return fmt.Errorf("buck2debug: invalid --materializations mode %q", c.Materializations)
		}
	}
	if c.UploadFinalArtifacts != "" {
		if kind != CommandBuild {
			return fmt.Errorf("buck2debug: %s does not accept --upload-final-artifacts", kind)
		}
		if !c.UploadFinalArtifacts.Valid() {
			return fmt.Errorf("buck2debug: invalid --upload-final-artifacts mode %q", c.UploadFinalArtifacts)
		}
	}
	if c.BuildReport != "" && !kind.supportsBuildReport() {
		return fmt.Errorf("buck2debug: %s does not accept --build-report", kind)
	}
	if c.KeepGoing && !kind.supportsKeepGoing() {
		return fmt.Errorf("buck2debug: %s does not accept --keep-going", kind)
	}
	if c.FailFast && !kind.supportsFailFast() {
		return fmt.Errorf("buck2debug: %s does not accept --fail-fast", kind)
	}
	if c.KeepGoing && c.FailFast {
		return errors.New("buck2debug: --keep-going and --fail-fast are mutually exclusive")
	}
	return nil
}

// Args validates c and returns the argument slice to pass to the buck2 binary.
func (c CommandConfig) Args() ([]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}

	kind := c.effectiveKind()
	universal := c.Common.universalArgs()
	sub := c.Common.subcommandArgs()
	extraCap := len(c.ExtraArgs) + len(c.Targets) + len(c.QueryArgs) + len(c.PassthroughArgs)
	args := make([]string, 0, len(universal)+len(sub)+extraCap+defaultArgsHeadroom)

	args = append(args, universal...)
	args = append(args, string(kind))

	if c.Materializations != "" {
		args = append(args, "--materializations="+string(c.Materializations))
	}
	if c.UploadFinalArtifacts != "" {
		args = append(args, "--upload-final-artifacts="+string(c.UploadFinalArtifacts))
	}
	if c.BuildReport != "" {
		args = append(args, "--build-report="+c.BuildReport)
	}
	if c.KeepGoing {
		args = append(args, "--keep-going")
	}
	if c.FailFast {
		args = append(args, "--fail-fast")
	}

	args = c.TargetConfig.appendArgs(args)
	args = append(args, sub...)
	args = c.Console.appendArgs(args)
	args = append(args, c.ExtraArgs...)

	if kind.IsQuery() {
		args = append(args, c.Query)
		args = append(args, c.QueryArgs...)
	} else {
		args = append(args, c.Targets...)
	}

	if len(c.PassthroughArgs) > 0 {
		args = append(args, argSeparator)
		args = append(args, c.PassthroughArgs...)
	}

	return args, nil
}

// Command builds an *exec.Cmd ready to execute the configured Buck2 subcommand.
func (c CommandConfig) Command(ctx context.Context) (*exec.Cmd, error) {
	args, err := c.Args()
	if err != nil {
		return nil, err
	}

	//nolint:gosec // Buck2Bin and CLI options are caller-supplied configuration.
	cmd := exec.CommandContext(ctx, c.buck2Bin(), args...)
	cmd.WaitDelay = DefaultGracefulTimeout
	if c.Dir != "" {
		cmd.Dir = c.Dir
	}
	return cmd, nil
}

// AttachConfig returns an AttachConfig that attaches `buck2 starlark
// debug-attach` to the same buckd daemon (matching Buck2Bin, Dir, and
// IsolationDir) with ReuseCurrentConfig enabled so attaching does not conflict
// with this command's configuration state.
func (c CommandConfig) AttachConfig() AttachConfig {
	return AttachConfig{
		Buck2Bin: c.Buck2Bin,
		Dir:      c.Dir,
		Common:   c.Common.DaemonAttachOptions(),
	}
}
