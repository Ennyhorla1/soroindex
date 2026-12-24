// Command sep47idx indexes Soroban contracts by the SEPs they declare,
// the interfaces they match, and (on testnet) the suites they pass.
//
// main.go only dispatches to subcommands; each subcommand lives in its
// own cmd_<name>.go file so that the CLI surface stays reviewable.
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/clierr"
)

// Exit codes are part of the CLI contract (CLAUDE.md §5.12) so scripts
// can tell "not found" apart from a real failure.
const (
	exitOK       = clierr.ExitOK
	exitError    = clierr.ExitError
	exitNotFound = clierr.ExitNotFound
)

// version is overwritten at link time with -X main.version=... so that
// a released binary reports its tag; "dev" marks a local build.
var version = "dev"

// command is one subcommand. run receives the arguments after the
// subcommand name and returns the process exit code.
type command struct {
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
	// files says the positional arguments are local paths, so shell
	// completion offers file names for them.
	files bool
	// argValues lists the accepted positional values for shell completion,
	// nil when they are free-form (contract IDs, Wasm hashes).
	argValues func() []string
}

// commands is the dispatch table. Each cmd_*.go file adds its entry in
// an init function, which keeps main.go free of per-command logic.
var commands = map[string]command{}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without os.Exit, so tests can drive the dispatcher.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		// SEP47IDX_JSON can ask for JSON even when no argument was given.
		if jsonRequested(args) {
			return fail(stderr, true, "sep47idx", clierr.Newf("bad_request", "no command given; run sep47idx help"))
		}
		errorf(stderr, "%s", usage())
		return exitError
	}
	name := args[0]
	if name == "--version" {
		return commands["version"].run(nil, stdout, stderr)
	}
	if name == "-h" || name == "--help" {
		if _, err := io.WriteString(stdout, usage()); err != nil {
			return exitError
		}
		return exitOK
	}
	if name == "help" {
		// "help" with no argument: print the command list.
		if len(args) == 1 {
			if _, err := io.WriteString(stdout, usage()); err != nil {
				return exitError
			}
			return exitOK
		}
		// "help <command>": delegate to that command's -h flag.
		sub := args[1]
		cmd, ok := commands[sub]
		if !ok {
			err := clierr.Newf("bad_request", "unknown command %q", sub)
			errorf(stderr, "sep47idx help: %v\n", err)
			return exitError
		}
		return cmd.run([]string{"-h"}, stdout, stderr)
	}
	cmd, ok := commands[name]
	if !ok {
		err := clierr.Newf("bad_request", "unknown command %q", name)
		if jsonRequested(args) {
			return fail(stderr, true, "sep47idx", err)
		}
		errorf(stderr, "sep47idx: %v\n\n%s", err, usage())
		return exitError
	}
	return cmd.run(args[1:], stdout, stderr)
}

// usage renders the command list in name order.
func usage() string {
	var b strings.Builder
	b.WriteString("usage: sep47idx <command> [flags]\n\ncommands:\n")
	for _, n := range commandNames() {
		fmt.Fprintf(&b, "  %-12s %s\n", n, commands[n].summary)
	}
	return b.String()
}

// commandNames lists the registered commands in name order. Help, shell
// completion and the docs check all walk the table through it, so they agree
// on what exists.
func commandNames() []string {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// errorf writes a diagnostic to stderr. The write error is discarded on
// purpose: if stderr itself is unwritable there is nowhere left to report
// it, and the caller's non-zero exit code still signals the failure.
func errorf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
