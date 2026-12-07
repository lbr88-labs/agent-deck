package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

// flagContract keeps accepted values and a usable example in help and parse
// errors, including errors raised before the command can validate its options.
type flagContract struct {
	metavar string
	allowed string
	example string
}

func (c flagContract) guidance(name string) string {
	return fmt.Sprintf("expected %s (example: --%s %s)", c.allowed, name, c.example)
}

func (c flagContract) invalid(name string) error {
	return fmt.Errorf("--%s: %s", name, c.guidance(name))
}

var claudeResumeContract = flagContract{"UUID", "a bare Claude conversation UUID (8-4-4-4-12 lowercase hex)", "91fd7978-1a2b-3c4d-5e6f-7a8b9c0d1e2f"}

var worktreeBranchContract = flagContract{"BRANCH", "a valid branch name (for Git, see git check-ref-format --branch)", "feature/task"}

const claudeExtraArgHelp = "One Claude CLI token (repeatable); requires -c claude. Example: --extra-arg --model --extra-arg opus. Stored as plaintext: no secrets."

type contractFlagValue struct {
	flag.Value
	name     string
	contract flagContract
	valid    func() bool
}

func (v contractFlagValue) String() string {
	if v.Value == nil {
		return ""
	}
	return v.Value.String()
}

func (v contractFlagValue) Set(raw string) error {
	if err := v.Value.Set(raw); err != nil {
		return fmt.Errorf("%w; %w", v.contract.invalid(v.name), err)
	}
	if v.valid != nil && !v.valid() {
		return v.contract.invalid(v.name)
	}
	return nil
}

func describeCLIFlag(fs *flag.FlagSet, name string, c flagContract, valid func() bool) {
	f := fs.Lookup(name)
	switch f.DefValue {
	case "", "0", "0s", "-1":
		// PrintDefaults compares against our wrapper's zero String value.
		f.DefValue = ""
	}
	f.Usage = "`" + c.metavar + "` " + f.Usage + "; " + c.guidance(name)
	f.Value = contractFlagValue{Value: f.Value, name: name, contract: c, valid: valid}
}

func durationCLIFlag(fs *flag.FlagSet, name string, fallback time.Duration, description string) *time.Duration {
	example := fallback
	if example <= 0 {
		example = 10 * time.Second
	}
	return checkedDurationCLIFlag(fs, name, fallback, description, durationContract("a Go duration with units", example.String()), nil)
}

func durationContract(allowed, example string) flagContract {
	return flagContract{"DURATION", allowed, example}
}

func checkedDurationCLIFlag(fs *flag.FlagSet, name string, fallback time.Duration, description string, c flagContract, validate func(time.Duration) bool) *time.Duration {
	value := fs.Duration(name, fallback, description)
	var valid func() bool
	if validate != nil {
		valid = func() bool { return validate(*value) }
	}
	describeCLIFlag(fs, name, c, valid)
	return value
}

func intContract(allowed, example string) flagContract {
	return flagContract{"N", allowed, example}
}

func integerCLIFlag(fs *flag.FlagSet, name string, fallback int, description string) *int {
	return checkedIntCLIFlag(fs, name, fallback, description, intContract("an integer", strconv.Itoa(fallback)), nil)
}

func positiveDurationCLIFlag(fs *flag.FlagSet, name string, fallback time.Duration, description, example string) *time.Duration {
	return checkedDurationCLIFlag(fs, name, fallback, description, durationContract("a positive Go duration with units", example), func(d time.Duration) bool { return d > 0 })
}

func checkedIntCLIFlag(fs *flag.FlagSet, name string, fallback int, description string, c flagContract, validate func(int) bool) *int {
	value := fs.Int(name, fallback, description)
	var valid func() bool
	if validate != nil {
		valid = func() bool { return validate(*value) }
	}
	describeCLIFlag(fs, name, c, valid)
	return value
}

func nonnegativeIntCLIFlag(fs *flag.FlagSet, name string, fallback int, description, example string) *int {
	return checkedIntCLIFlag(fs, name, fallback, description, intContract("a non-negative integer", example), func(n int) bool { return n >= 0 })
}

func checkedStringCLIFlag(fs *flag.FlagSet, name, fallback, description string, c flagContract, validate func(string) bool) *string {
	value := fs.String(name, fallback, description)
	describeCLIFlag(fs, name, c, func() bool { return validate(*value) })
	return value
}

// Hub command handlers return parse errors to their dispatcher. Suppress the
// flag package's duplicate diagnostics without discarding flag help as well.
func newHubCLIFlagSet(name string) *flag.FlagSet {
	return newHubCLIFlagSetWithSyntax(name, "[options]")
}

func newHubCLIFlagSetWithSyntax(name, syntax string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: agent-deck %s %s\n", name, syntax)
		printHubFlagDefaults(fs)
	}
	return fs
}

func printHubFlagDefaults(fs *flag.FlagSet) {
	output := fs.Output()
	fs.SetOutput(os.Stderr)
	fs.PrintDefaults()
	fs.SetOutput(output)
}
