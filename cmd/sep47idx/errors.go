package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/clierr"
)

// errorBody matches the API error shape (CLAUDE.md §5.11), so one parser
// handles both a failed request and a failed CLI command.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// jsonRequested reports whether this invocation asked for JSON errors. It
// runs before flag parsing so a malformed flag still gets the JSON form, and
// it honours SEP47IDX_JSON for the same reason.
func jsonRequested(args []string) bool {
	if argBool(args, "json") {
		return true
	}
	if v, ok := os.LookupEnv("SEP47IDX_JSON"); ok && v != "" {
		b, err := strconv.ParseBool(v)
		return err == nil && b
	}
	return false
}

// argBool reports whether args switch on the boolean flag name, in any form
// the flag package accepts (-name, --name, -name=true, --name=1). It reads
// the raw arguments, so it works before, and despite, a failed parse.
func argBool(args []string, name string) bool {
	for _, a := range args {
		if a == "--"+name || a == "-"+name {
			return true
		}
		for _, prefix := range []string{"--" + name + "=", "-" + name + "="} {
			if v, ok := strings.CutPrefix(a, prefix); ok {
				b, err := strconv.ParseBool(v)
				return err == nil && b
			}
		}
	}
	return false
}

// fail writes err in the requested form and returns its catalog exit status.
// JSON goes to stderr because that is where the command's diagnostics belong;
// stdout carries only requested output.
func fail(stderr io.Writer, jsonMode bool, command string, err error) int {
	code, exit := clierr.Classify(err)
	if !jsonMode {
		errorf(stderr, "sep47idx %s: %v\n", command, err)
		return exit
	}
	var body errorBody
	body.Error.Code = code
	body.Error.Message = err.Error()
	// If stderr is unwritable there is nowhere left to report the write
	// failure; the non-zero exit status still signals it.
	_ = json.NewEncoder(stderr).Encode(body)
	return exit
}

// parse treats a flag syntax error as bad input; -h/-help still returns
// flag.ErrHelp so callers can exit 0 after printing usage.
func parse(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return clierr.Newf("bad_request", "%v", err)
	}
	return err
}

// newFlagSet keeps flag diagnostics out of a JSON error stream. The caller
// still receives the parse error and prints it through fail. Every command
// builds its flags here, which is how commandFlags finds them.
func newFlagSet(name string, stderr io.Writer, jsonMode bool) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if probe, ok := stderr.(*flagProbe); ok {
		probe.sets = append(probe.sets, fs)
	}
	if jsonMode {
		fs.SetOutput(io.Discard)
	} else {
		fs.SetOutput(stderr)
	}
	return track(fs)
}

// onFlagSet observes each command's flag set. Only tests replace it, to check
// that -h lists every flag the command registered.
var onFlagSet = func(*flag.FlagSet) {}

// track hands fs to onFlagSet and returns it. Every command flag set goes
// through it, so none escapes the help test.
func track(fs *flag.FlagSet) *flag.FlagSet {
	onFlagSet(fs)
	return fs
}
