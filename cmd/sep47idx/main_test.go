package main

import (
	"bytes"
	"errors"
	"flag"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"no args prints usage to stderr and fails", nil, exitError, "", "usage: sep47idx"},
		{"help prints usage to stdout and succeeds", []string{"help"}, exitOK, "usage: sep47idx", ""},
		{"--help is an alias for help", []string{"--help"}, exitOK, "usage: sep47idx", ""},
		{"help version shows version flags and exits 0", []string{"help", "version"}, exitOK, "", ""},
		{"help nosuch exits 1 and names the command", []string{"help", "nosuch"}, exitError, "", `unknown command "nosuch"`},
		{"unknown command fails and names it", []string{"nope"}, exitError, "", `unknown command "nope"`},
		{"version prints version and toolchain", []string{"version"}, exitOK, "sep47idx dev (" + runtime.Version(), ""},
		{"--version is an alias for version", []string{"--version"}, exitOK, "sep47idx dev (" + runtime.Version(), ""},
		{"version rejects positional args", []string{"version", "extra"}, exitError, "", "takes no arguments"},
		{"version rejects unknown flags", []string{"version", "-x"}, exitError, "", "flag provided but not defined"},
		{"version prints version as JSON", []string{"version", "--json"}, exitOK, "go_version", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(tt.args, &out, &errb)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if tt.wantStdout != "" && !strings.Contains(out.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want substring %q", out.String(), tt.wantStdout)
			}
			if tt.wantStderr != "" && !strings.Contains(errb.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", errb.String(), tt.wantStderr)
			}
		})
	}
}

func TestUsageListsVersion(t *testing.T) {
	if u := usage(); !strings.Contains(u, "version") {
		t.Fatalf("usage does not list the version command:\n%s", u)
	}
}

func TestAllBuiltCommandsAreRegistered(t *testing.T) {
	for _, name := range []string{"phase0", "sync", "serve", "query", "contract", "wasm", "stats", "gap", "check", "version"} {
		if _, ok := commands[name]; !ok {
			t.Errorf("command %s missing on %s/%s", name, runtime.GOOS, runtime.GOARCH)
		}
	}
}

func TestEveryCommandAcceptsHelp(t *testing.T) {
	t.Setenv("SEP47IDX_JSON", "")
	var sets []*flag.FlagSet
	onFlagSet = func(fs *flag.FlagSet) { sets = append(sets, fs) }
	t.Cleanup(func() { onFlagSet = func(*flag.FlagSet) {} })

	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		t.Run(name+" exits 0 on -h and lists every flag", func(t *testing.T) {
			sets = nil
			var out, errb bytes.Buffer
			if code := run([]string{name, "-h"}, &out, &errb); code != exitOK {
				t.Fatalf("exit code = %d, want %d; stderr = %q", code, exitOK, errb.String())
			}
			if len(sets) != 1 {
				t.Fatalf("tracked %d flag sets, want 1: build it with newFlagSet or track", len(sets))
			}
			help := out.String() + errb.String()
			sets[0].VisitAll(func(f *flag.Flag) {
				line := regexp.MustCompile(`(?m)^  -` + regexp.QuoteMeta(f.Name) + `(\s|$)`)
				if !line.MatchString(help) {
					t.Errorf("help does not list -%s:\n%s", f.Name, help)
				}
			})
		})
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestStdoutWriteFailureIsAnError(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"help"}} {
		t.Run(args[0]+" fails when stdout is unwritable", func(t *testing.T) {
			if code := run(args, failWriter{}, &bytes.Buffer{}); code != exitError {
				t.Fatalf("exit code = %d, want %d", code, exitError)
			}
		})
	}
}
