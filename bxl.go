package buck2debug

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const bxlFileSuffix = ".bxl"

// BXLLabel represents a parsed Buck2 BXL function label of the form
// `[cell]//path/to/file.bxl:function` or relative `path/to/file.bxl:function`.
type BXLLabel struct {
	// Cell is the optional cell alias before "//". Empty for root-cell labels
	// ("//path/file.bxl:fn") and relative labels ("file.bxl:fn").
	Cell string

	// Path is the `.bxl` file path relative to the cell (or working directory
	// when Relative is true).
	Path string

	// Function is the BXL function name after ":".
	Function string

	// Relative is true when the label had no "//" cell separator.
	Relative bool
}

// String formats l back into Buck2 CLI label syntax.
func (l BXLLabel) String() string {
	if l.Relative {
		return l.Path + ":" + l.Function
	}
	return l.Cell + "//" + l.Path + ":" + l.Function
}

// ParseBXLLabel parses and validates a Buck2 BXL function label as accepted by
// `buck2 bxl <BXL label>` (`[cell]//path/file.bxl:function` or relative
// `path/file.bxl:function`).
func ParseBXLLabel(raw string) (BXLLabel, error) {
	if raw == "" {
		return BXLLabel{}, errors.New("buck2debug: BXL label must not be empty")
	}
	if err := validatePositional(raw); err != nil {
		return BXLLabel{}, err
	}

	colonIdx := strings.LastIndexByte(raw, ':')
	if colonIdx < 0 {
		return BXLLabel{}, fmt.Errorf(
			"buck2debug: invalid BXL label %q: expected [cell]//path/file.bxl:function",
			raw,
		)
	}

	filePart := raw[:colonIdx]
	fnName := raw[colonIdx+1:]
	if !isStarlarkIdentifier(fnName) {
		return BXLLabel{}, fmt.Errorf(
			"buck2debug: invalid BXL label %q: invalid function name %q",
			raw,
			fnName,
		)
	}

	var label BXLLabel
	label.Function = fnName

	if cell, rest, hasCellSep := strings.Cut(filePart, "//"); hasCellSep {
		if containsWhitespace(cell) || strings.ContainsAny(cell, "/\\:") {
			return BXLLabel{}, fmt.Errorf(
				"buck2debug: invalid BXL label %q: invalid cell name %q",
				raw,
				cell,
			)
		}
		label.Cell = cell
		label.Path = rest
	} else {
		label.Relative = true
		label.Path = filePart
	}

	if err := validateBXLFilePath(label.Path); err != nil {
		return BXLLabel{}, fmt.Errorf("buck2debug: invalid BXL label %q: %w", raw, err)
	}
	return label, nil
}

func validateBXLFilePath(p string) error {
	if p == "" || containsWhitespace(p) || strings.ContainsRune(p, '\\') || strings.HasPrefix(p, "/") {
		return fmt.Errorf("invalid BXL file path %q", p)
	}
	if strings.Contains(p, "//") {
		return fmt.Errorf("BXL file path %q contains empty path segment", p)
	}

	segments := strings.Split(p, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("BXL file path %q contains invalid segment %q", p, seg)
		}
	}

	base := segments[len(segments)-1]
	if !strings.HasSuffix(base, bxlFileSuffix) || len(base) <= len(bxlFileSuffix) {
		return fmt.Errorf("BXL file path %q must reference a .bxl file", p)
	}
	return nil
}

func isStarlarkIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		isLetter := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
		isDigit := b >= '0' && b <= '9'
		if i == 0 {
			if !isLetter {
				return false
			}
		} else if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// BXLConfig configures a `buck2 bxl` invocation to execute and debug a Buck2
// BXL script.
//
// In Buck2, BXL scripts execute inside the buckd daemon and are debugged by
// attaching `buck2 starlark debug-attach` to the same isolation directory.
// Call AttachConfig() to obtain a daemon-matched AttachConfig for Bridge or
// ListenAndServeOnce.
type BXLConfig struct {
	// Buck2Bin is the path or name of the buck2 executable.
	// Defaults to DefaultBuck2Bin ("buck2").
	Buck2Bin string

	// Dir is the working directory for the buck2 subprocess.
	Dir string

	// Label is the required BXL function label of the form
	// `[cell]//path/file.bxl:function` (or relative `path/file.bxl:function`).
	Label string

	// BXLArgs are script-specific arguments passed after `--` to the BXL script
	// (`buck2 bxl [OPTIONS] <BXL label> -- <BXL INPUT ARGS>...`).
	BXLArgs []string

	// Materializations controls `-M` / `--materializations` ("all" or "none").
	Materializations MaterializationMode

	// UploadFinalArtifacts controls `--upload-final-artifacts` ("always" or "never").
	UploadFinalArtifacts UploadFinalArtifactsMode

	// UserEventLog writes user events to a JSONL file (`--user-event-log`).
	UserEventLog string

	// BuildReport writes a build report to a file or "-" for stdout
	// (`--build-report`).
	BuildReport string

	// KeepGoing passes `--keep-going` (mutually exclusive with FailFast).
	KeepGoing bool

	// FailFast passes `--fail-fast` (mutually exclusive with KeepGoing).
	FailFast bool

	// TargetConfig configures `--target-platforms` and `-m` modifiers.
	// TargetUniverse is rejected because `buck2 bxl` does not accept `-u`.
	TargetConfig TargetConfigOptions

	// Common configures universal, buckconfig, Starlark, and event-log options.
	Common CommonOptions

	// Console configures `--console` and `--no-interactive-console`.
	Console ConsoleOptions

	// ExtraArgs are appended after structured BXL flags and before Label. They
	// are not checked: Buck2 expands "@file" and "--flagfile file". Write a flag
	// with a value as "--flag=value".
	ExtraArgs []string
}

func (c BXLConfig) buck2Bin() string {
	if c.Buck2Bin == "" {
		return DefaultBuck2Bin
	}
	return c.Buck2Bin
}

// Validate checks that c defines a valid `buck2 bxl` invocation.
func (c BXLConfig) Validate() error {
	if _, err := ParseBXLLabel(c.Label); err != nil {
		return err
	}
	if c.Materializations != "" && !c.Materializations.Valid() {
		return fmt.Errorf("buck2debug: invalid --materializations mode %q", c.Materializations)
	}
	if c.UploadFinalArtifacts != "" && !c.UploadFinalArtifacts.Valid() {
		return fmt.Errorf("buck2debug: invalid --upload-final-artifacts mode %q", c.UploadFinalArtifacts)
	}
	if c.KeepGoing && c.FailFast {
		return errors.New("buck2debug: --keep-going and --fail-fast are mutually exclusive")
	}
	if err := c.TargetConfig.validate("bxl", true, false); err != nil {
		return err
	}
	if err := c.Common.Validate(); err != nil {
		return err
	}
	return c.Console.Validate()
}

// Args validates c and returns the argument slice to pass to the buck2 binary.
func (c BXLConfig) Args() ([]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}

	universal := c.Common.universalArgs()
	sub := c.Common.subcommandArgs()
	args := make([]string, 0, len(universal)+len(sub)+len(c.ExtraArgs)+len(c.BXLArgs)+defaultArgsHeadroom)
	args = append(args, universal...)
	args = append(args, "bxl")

	if c.Materializations != "" {
		args = append(args, "--materializations="+string(c.Materializations))
	}
	if c.UploadFinalArtifacts != "" {
		args = append(args, "--upload-final-artifacts="+string(c.UploadFinalArtifacts))
	}
	if c.UserEventLog != "" {
		args = append(args, "--user-event-log="+c.UserEventLog)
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
	args = append(args, c.Label)

	if len(c.BXLArgs) > 0 {
		args = append(args, argSeparator)
		args = append(args, c.BXLArgs...)
	}

	return args, nil
}

// Command builds an *exec.Cmd ready to execute `buck2 bxl`.
func (c BXLConfig) Command(ctx context.Context) (*exec.Cmd, error) {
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
// with the BXL invocation's configuration state.
func (c BXLConfig) AttachConfig() AttachConfig {
	return AttachConfig{
		Buck2Bin: c.Buck2Bin,
		Dir:      c.Dir,
		Common:   c.Common.DaemonAttachOptions(),
	}
}
