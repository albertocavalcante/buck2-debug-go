package buck2debug

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	// DefaultIsolationDir is Buck2's default `--isolation-dir` value when neither
	// the flag nor BUCK_ISOLATION_DIR is set.
	DefaultIsolationDir = "v2"

	// EnvIsolationDir is the environment variable Buck2 reads for the default
	// isolation directory when `--isolation-dir` is not passed on the command line.
	EnvIsolationDir = "BUCK_ISOLATION_DIR"

	reservedIsolationDirPrefix = "._buck2"
	argSeparator               = "--"
	flagValuePairArgs          = 2
	defaultArgsHeadroom        = 4
)

// PreemptibleMode controls when Buck2 allows another command targeting the same
// isolation directory to preempt this invocation (`--preemptible`).
type PreemptibleMode string

const (
	// PreemptibleNever blocks conflicting commands until this command completes
	// (Buck2's default).
	PreemptibleNever PreemptibleMode = "never"

	// PreemptibleAlways interrupts this command whenever another command starts,
	// even if they could run in parallel.
	PreemptibleAlways PreemptibleMode = "always"

	// PreemptibleOnDifferentState interrupts this command when another command
	// starts with incompatible config or filesystem state.
	PreemptibleOnDifferentState PreemptibleMode = "ondifferentstate"
)

// Valid reports whether m is a recognized Buck2 `--preemptible` value.
func (m PreemptibleMode) Valid() bool {
	switch m {
	case PreemptibleNever, PreemptibleAlways, PreemptibleOnDifferentState:
		return true
	default:
		return false
	}
}

// ExitWhenMode controls whether Buck2 fails an invocation based on daemon state
// (`--exit-when`).
type ExitWhenMode string

const (
	// ExitWhenNever executes the command normally (Buck2's default).
	ExitWhenNever ExitWhenMode = "never"

	// ExitWhenDifferentState fails the command if another command is already
	// running with a different state.
	ExitWhenDifferentState ExitWhenMode = "differentstate"

	// ExitWhenNotIdle fails the command if any other command is already running.
	ExitWhenNotIdle ExitWhenMode = "notidle"
)

// Valid reports whether m is a recognized Buck2 `--exit-when` value.
func (m ExitWhenMode) Valid() bool {
	switch m {
	case ExitWhenNever, ExitWhenDifferentState, ExitWhenNotIdle:
		return true
	default:
		return false
	}
}

// ConsoleMode selects Buck2's console output renderer (`--console`).
type ConsoleMode string

const (
	ConsoleAuto        ConsoleMode = "auto"
	ConsoleNone        ConsoleMode = "none"
	ConsoleSimple      ConsoleMode = "simple"
	ConsoleSimpleNoTty ConsoleMode = "simplenotty"
	ConsoleSimpleTty   ConsoleMode = "simpletty"
	ConsoleSuper       ConsoleMode = "super"
)

// Valid reports whether m is a recognized Buck2 `--console` value.
func (m ConsoleMode) Valid() bool {
	switch m {
	case ConsoleAuto, ConsoleNone, ConsoleSimple, ConsoleSimpleNoTty, ConsoleSimpleTty, ConsoleSuper:
		return true
	default:
		return false
	}
}

// MaterializationMode controls final artifact materialization (`-M` /
// `--materializations`).
type MaterializationMode string

const (
	MaterializationsAll  MaterializationMode = "all"
	MaterializationsNone MaterializationMode = "none"
)

// Valid reports whether m is a recognized Buck2 `--materializations` value.
func (m MaterializationMode) Valid() bool {
	switch m {
	case MaterializationsAll, MaterializationsNone:
		return true
	default:
		return false
	}
}

// UploadFinalArtifactsMode controls whether final artifacts are uploaded
// (`--upload-final-artifacts`).
type UploadFinalArtifactsMode string

const (
	UploadFinalArtifactsAlways UploadFinalArtifactsMode = "always"
	UploadFinalArtifactsNever  UploadFinalArtifactsMode = "never"
)

// Valid reports whether m is a recognized Buck2 `--upload-final-artifacts` value.
func (m UploadFinalArtifactsMode) Valid() bool {
	switch m {
	case UploadFinalArtifactsAlways, UploadFinalArtifactsNever:
		return true
	default:
		return false
	}
}

// ConfigOverride represents a single Buck2 configuration override, either an
// inline `-c section.option=value` value or a `--config-file path` file.
//
// Relative order between `-c` values and `--config-file` files is significant
// in Buck2; passing them as an ordered slice preserves exact evaluation order.
type ConfigOverride struct {
	// Value is an inline buckconfig override passed via `-c` (for example
	// "build.foo=bar", "cell//section.option=value", or "client.id=" to unset).
	// Mutually exclusive with File.
	Value string

	// File is a config file path passed via `--config-file` (for example
	// "mode/dev" or "cell//mode/dev"). Mutually exclusive with Value.
	File string
}

// ConfigValue constructs an inline `-c` buckconfig override.
func ConfigValue(expr string) ConfigOverride {
	return ConfigOverride{Value: expr}
}

// ConfigFile constructs a `--config-file` buckconfig override.
func ConfigFile(path string) ConfigOverride {
	return ConfigOverride{File: path}
}

// Validate checks that o specifies exactly one valid `-c` value or
// `--config-file` path.
func (o ConfigOverride) Validate() error {
	switch {
	case o.Value == "" && o.File == "":
		return errors.New("buck2debug: config override must set either Value or File")
	case o.Value != "" && o.File != "":
		return errors.New("buck2debug: config override cannot set both Value and File")
	case o.File != "":
		if strings.TrimSpace(o.File) == "" {
			return errors.New("buck2debug: config file path must not be blank")
		}
		return nil
	default:
		return validateConfigValue(o.Value)
	}
}

func (o ConfigOverride) appendArgs(args []string) []string {
	if o.File != "" {
		return append(args, "--config-file="+o.File)
	}
	return append(args, "--config="+o.Value)
}

func validateConfigValue(expr string) error {
	key, _, hasEq := strings.Cut(expr, "=")
	if !hasEq || key == "" {
		return fmt.Errorf("buck2debug: invalid -c config override %q: expected [cell//]section.option=value", expr)
	}

	sectionOption := key
	if cell, rest, hasCell := strings.Cut(key, "//"); hasCell {
		if containsWhitespace(cell) {
			return fmt.Errorf("buck2debug: invalid -c config override %q: cell name contains whitespace", expr)
		}
		sectionOption = rest
	}

	section, option, hasDot := strings.Cut(sectionOption, ".")
	if !hasDot || section == "" || option == "" || containsWhitespace(sectionOption) {
		return fmt.Errorf("buck2debug: invalid -c config override %q: expected [cell//]section.option=value", expr)
	}
	return nil
}

// ValidateIsolationDir validates a Buck2 `--isolation-dir` name against Buck2's
// isolation directory rules: a non-empty single directory name, not "." or "..",
// not starting with the reserved "._buck2" prefix, and using only lowercase
// ASCII letters, digits, and the symbols `_`, `.`, `=`, `-`, `~`, `@`, `!`, `+`.
func ValidateIsolationDir(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("buck2debug: invalid isolation dir %q: must be a directory name", name)
	}
	if strings.HasPrefix(name, reservedIsolationDirPrefix) {
		return fmt.Errorf(
			"buck2debug: invalid isolation dir %q: prefix %q is reserved for buck2 internal use",
			name,
			reservedIsolationDirPrefix,
		)
	}
	for i := range len(name) {
		if !isValidIsolationDirByte(name[i]) {
			return fmt.Errorf(
				"buck2debug: invalid isolation dir %q: allowed characters are lowercase ASCII letters, digits, and _ . = - ~ @ ! +",
				name,
			)
		}
	}
	return nil
}

func isValidIsolationDirByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '_', '.', '=', '-', '~', '@', '!', '+':
		return true
	default:
		return false
	}
}

func validateClientMetadata(entry string) error {
	key, _, hasEq := strings.Cut(entry, "=")
	if !hasEq || !isSnakeCaseIdentifier(key) {
		return fmt.Errorf(
			"buck2debug: invalid --client-metadata %q: expected snake_case_key=value",
			entry,
		)
	}
	return nil
}

// isSnakeCaseIdentifier matches Buck2's client metadata key grammar:
// ^[a-z][a-z0-9]*(_[a-z][a-z0-9]*)*$.
func isSnakeCaseIdentifier(s string) bool {
	if s == "" {
		return false
	}
	expectSegmentStart := true
	for i := range len(s) {
		b := s[i]
		if expectSegmentStart {
			if b < 'a' || b > 'z' {
				return false
			}
			expectSegmentStart = false
			continue
		}
		if b == '_' {
			expectSegmentStart = true
			continue
		}
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') {
			return false
		}
	}
	return !expectSegmentStart
}

// validatePositional rejects an argument that Buck2 would not read as a target,
// query or label. Buck2 replaces "@file" with the arguments in the file, and runs
// the file if it is a Python script. Option values cannot be read this way because
// they are always passed as "--flag=value".
func validatePositional(arg string) error {
	if strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "@") {
		return fmt.Errorf("buck2debug: invalid argument %q: must not start with \"-\" or \"@\"", arg)
	}
	return nil
}

func containsWhitespace(s string) bool {
	return strings.ContainsAny(s, " \t\r\n")
}

// CommonOptions holds Buck2 universal, buckconfig, Starlark, and event-log CLI
// options shared by `buck2 starlark debug-attach`, `buck2 bxl`, and target or
// query commands.
type CommonOptions struct {
	// IsolationDir selects the buck-out isolation directory (`--isolation-dir`).
	// Two buck2 invocations share a buckd daemon if and only if they use the
	// same isolation directory. When empty, Buck2 defaults to DefaultIsolationDir
	// ("v2") or BUCK_ISOLATION_DIR.
	IsolationDir string

	// Verbose sets Buck2's logging verbosity (`-v`), for example "0", "2", or
	// "1,stderr".
	Verbose string

	// ClientMetadata injects `key=value` entries into Buck2's logging
	// (`--client-metadata`), where each key must be a snake_case identifier.
	ClientMetadata []string

	// ConfigOverrides applies ordered `-c` and `--config-file` overrides.
	ConfigOverrides []ConfigOverride

	// ReuseCurrentConfig passes `--reuse-current-config`, reusing the active
	// command's config values if a previous command exists. This is particularly
	// useful for `starlark debug-attach` so attaching does not conflict with the
	// target or BXL command being debugged.
	ReuseCurrentConfig bool

	// Preemptible configures `--preemptible` behavior for same-isolation-dir
	// concurrent invocations.
	Preemptible PreemptibleMode

	// ExitWhen configures `--exit-when` behavior based on daemon state.
	ExitWhen ExitWhenMode

	// Stack enables `--stack` to record Starlark call stacks.
	Stack bool

	// DisableStarlarkTypes passes `--disable-starlark-types` to disable runtime
	// type checking in the Starlark interpreter.
	DisableStarlarkTypes bool

	// EventLog writes Buck2 events to the given path (`--event-log`).
	EventLog string

	// WriteBuildID writes the command invocation UUID to the given path
	// (`--write-build-id`).
	WriteBuildID string

	// CommandReportPath writes the command report to the given path
	// (`--command-report-path`).
	CommandReportPath string
}

// EffectiveIsolationDir returns the isolation directory that Buck2 will use:
// o.IsolationDir, then the BUCK_ISOLATION_DIR environment variable, then
// DefaultIsolationDir.
func (o CommonOptions) EffectiveIsolationDir() string {
	return cmp.Or(o.IsolationDir, os.Getenv("BUCK_ISOLATION_DIR"), DefaultIsolationDir)
}

// DaemonAttachOptions returns a CommonOptions configured to attach `buck2
// starlark debug-attach` to the same buckd daemon as o without invalidating or
// conflicting with the command's active buckconfig state.
func (o CommonOptions) DaemonAttachOptions() CommonOptions {
	return CommonOptions{
		IsolationDir:       o.IsolationDir,
		ReuseCurrentConfig: true,
	}
}

// Validate verifies all populated fields in o against Buck2's CLI rules.
func (o CommonOptions) Validate() error {
	if o.IsolationDir != "" {
		if err := ValidateIsolationDir(o.IsolationDir); err != nil {
			return err
		}
	}
	if o.Verbose != "" && strings.TrimSpace(o.Verbose) == "" {
		return errors.New("buck2debug: verbose value must not be blank")
	}
	for _, entry := range o.ClientMetadata {
		if err := validateClientMetadata(entry); err != nil {
			return err
		}
	}
	for _, ov := range o.ConfigOverrides {
		if err := ov.Validate(); err != nil {
			return err
		}
	}
	if o.Preemptible != "" && !o.Preemptible.Valid() {
		return fmt.Errorf("buck2debug: invalid --preemptible mode %q", o.Preemptible)
	}
	if o.ExitWhen != "" && !o.ExitWhen.Valid() {
		return fmt.Errorf("buck2debug: invalid --exit-when mode %q", o.ExitWhen)
	}
	return nil
}

func (o CommonOptions) universalArgs() []string {
	args := make([]string, 0, len(o.ClientMetadata)*flagValuePairArgs)
	if o.IsolationDir != "" {
		args = append(args, "--isolation-dir="+o.IsolationDir)
	}
	if o.Verbose != "" {
		args = append(args, "--verbose="+o.Verbose)
	}
	for _, entry := range o.ClientMetadata {
		args = append(args, "--client-metadata="+entry)
	}
	return args
}

func (o CommonOptions) subcommandArgs() []string {
	args := make([]string, 0, len(o.ConfigOverrides)*flagValuePairArgs)
	for _, ov := range o.ConfigOverrides {
		args = ov.appendArgs(args)
	}
	if o.ReuseCurrentConfig {
		args = append(args, "--reuse-current-config")
	}
	if o.Preemptible != "" {
		args = append(args, "--preemptible="+string(o.Preemptible))
	}
	if o.ExitWhen != "" {
		args = append(args, "--exit-when="+string(o.ExitWhen))
	}
	if o.Stack {
		args = append(args, "--stack")
	}
	if o.DisableStarlarkTypes {
		args = append(args, "--disable-starlark-types")
	}
	if o.EventLog != "" {
		args = append(args, "--event-log="+o.EventLog)
	}
	if o.WriteBuildID != "" {
		args = append(args, "--write-build-id="+o.WriteBuildID)
	}
	if o.CommandReportPath != "" {
		args = append(args, "--command-report-path="+o.CommandReportPath)
	}
	return args
}

// TargetConfigOptions holds Buck2's target configuration flags:
// `--target-platforms`, `-m`/`--modifier`, and `-u`/`--target-universe`.
//
// Note that Buck2 only accepts `-u`/`--target-universe` on `build`, `run`, and
// `cquery`, and ignores `--target-platforms` and `--modifier` on `uquery`.
// Command builders validate these constraints automatically.
type TargetConfigOptions struct {
	// TargetPlatforms selects a single configuration platform target
	// (`--target-platforms`).
	TargetPlatforms string

	// Modifiers passes one `-m <value>` flag per configuration modifier.
	Modifiers []string

	// TargetUniverse passes `-u <t1,t2,...>` for commands that accept a
	// configured target universe (`build`, `run`, `cquery`).
	TargetUniverse []string
}

func (t TargetConfigOptions) validate(cmdName string, allowPlatforms, allowUniverse bool) error {
	if t.TargetPlatforms != "" {
		if !allowPlatforms {
			return fmt.Errorf("buck2debug: %s does not accept --target-platforms", cmdName)
		}
		if strings.TrimSpace(t.TargetPlatforms) == "" {
			return errors.New("buck2debug: --target-platforms must not be blank")
		}
	}
	// Modifiers configure targets just as a platform does, so a command that
	// ignores one ignores the other.
	if len(t.Modifiers) > 0 && !allowPlatforms {
		return fmt.Errorf("buck2debug: %s does not accept --modifier", cmdName)
	}
	for _, mod := range t.Modifiers {
		if strings.TrimSpace(mod) == "" {
			return errors.New("buck2debug: modifier value must not be blank")
		}
	}
	if len(t.TargetUniverse) > 0 {
		if !allowUniverse {
			return fmt.Errorf("buck2debug: %s does not accept --target-universe", cmdName)
		}
		for _, target := range t.TargetUniverse {
			if strings.TrimSpace(target) == "" || strings.Contains(target, ",") {
				return fmt.Errorf("buck2debug: invalid --target-universe entry %q", target)
			}
		}
	}
	return nil
}

func (t TargetConfigOptions) appendArgs(args []string) []string {
	if len(t.TargetUniverse) > 0 {
		args = append(args, "--target-universe="+strings.Join(t.TargetUniverse, ","))
	}
	if t.TargetPlatforms != "" {
		args = append(args, "--target-platforms="+t.TargetPlatforms)
	}
	for _, mod := range t.Modifiers {
		args = append(args, "--modifier="+mod)
	}
	return args
}

// ConsoleOptions holds Buck2's console flags (`--console` and
// `--no-interactive-console`) for commands such as `bxl`, `build`, `test`,
// `run`, and queries. Note that `buck2 starlark debug-attach` fixes its console
// internally and does not accept these flags.
type ConsoleOptions struct {
	// Console selects the console renderer (`--console`).
	Console ConsoleMode

	// NoInteractiveConsole passes `--no-interactive-console`.
	NoInteractiveConsole bool
}

// Validate checks that Console, if set, is a recognized Buck2 console mode.
func (c ConsoleOptions) Validate() error {
	if c.Console != "" && !c.Console.Valid() {
		return fmt.Errorf("buck2debug: invalid --console mode %q", c.Console)
	}
	return nil
}

func (c ConsoleOptions) appendArgs(args []string) []string {
	if c.Console != "" {
		args = append(args, "--console="+string(c.Console))
	}
	if c.NoInteractiveConsole {
		args = append(args, "--no-interactive-console")
	}
	return args
}
