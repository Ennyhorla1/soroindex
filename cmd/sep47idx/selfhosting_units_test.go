package main

import (
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/config"
)

// unit is one systemd unit file documented in docs/self-hosting.md.
type unit struct{ name, body string }

var (
	unitHeading = regexp.MustCompile(`^#{2,4} (\S+\.(?:service|socket|timer))\s*$`)
	unitFence   = regexp.MustCompile("^```(\\w*)\\s*$")
)

// documentedUnits returns every ```ini block that follows a "### name.service"
// heading, so the docs are the single source for the units CI verifies.
func documentedUnits(t *testing.T, path string) []unit {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- a docs page in this repository, named by the test
	if err != nil {
		t.Fatal(err)
	}
	var units []unit
	var name string
	var body []string
	in := false
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case in && strings.HasPrefix(line, "```"):
			units = append(units, unit{name, strings.Join(body, "\n") + "\n"})
			in, name, body = false, "", nil
		case in:
			body = append(body, line)
		case unitHeading.MatchString(line):
			name = unitHeading.FindStringSubmatch(line)[1]
		case name != "":
			if m := unitFence.FindStringSubmatch(line); m != nil && m[1] == "ini" {
				in = true
			}
		}
	}
	return units
}

// execArgs joins backslash continuations and returns the words of every
// ExecStart line, without the leading "-" or "@" prefixes systemd allows.
func execArgs(body string) [][]string {
	var out [][]string
	body = strings.ReplaceAll(body, "\\\n", " ")
	for _, line := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
			out = append(out, strings.Fields(strings.TrimLeft(v, "-@+!:")))
		}
	}
	return out
}

// unitFlagSet is the flag set the named subcommand parses, built from the
// same registration functions the command uses.
func unitFlagSet(sub string) *flag.FlagSet {
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	config.RegisterCommon(fs)
	switch sub {
	case "serve":
		_ = registerServeFlags(fs)
	case "sync":
		config.RegisterLimits(fs)
		_ = registerSyncFlags(fs)
	default:
		return nil
	}
	return fs
}

func TestDocumentedSystemdUnitsUseFlagsTheBinaryAccepts(t *testing.T) {
	units := documentedUnits(t, "../../docs/self-hosting.md")
	if len(units) < 2 {
		t.Fatalf("found %d systemd units in docs/self-hosting.md, want the sync and serve units", len(units))
	}
	for _, u := range units {
		t.Run(u.name, func(t *testing.T) {
			execs := execArgs(u.body)
			if len(execs) == 0 {
				t.Fatal("unit has no ExecStart")
			}
			for _, words := range execs {
				if len(words) < 2 || !strings.HasSuffix(words[0], "/sep47idx") {
					t.Fatalf("ExecStart %v does not run sep47idx <command>", words)
				}
				fs := unitFlagSet(words[1])
				if fs == nil {
					t.Fatalf("unit runs %q, which this test cannot check: add it to unitFlagSet", words[1])
				}
				fs.SetOutput(&strings.Builder{})
				if err := fs.Parse(words[2:]); err != nil {
					t.Fatalf("sep47idx %s rejects the documented flags: %v", words[1], err)
				}
				if fs.NArg() != 0 {
					t.Fatalf("unexpected positional arguments %v", fs.Args())
				}
			}
		})
	}
}

func TestUnitExtraction(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/d.md"
	doc := "# T\n\n### a.service\n\n```ini\n[Service]\nExecStart=/usr/local/bin/sep47idx serve \\\n  --addr :1 \\\n  --rate-limit 5\n```\n\n```ini\n[Ignored]\n```\n"
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	units := documentedUnits(t, p)
	if len(units) != 1 || units[0].name != "a.service" {
		t.Fatalf("units = %+v", units)
	}
	got := execArgs(units[0].body)
	if len(got) != 1 || strings.Join(got[0], " ") != "/usr/local/bin/sep47idx serve --addr :1 --rate-limit 5" {
		t.Fatalf("exec = %v", got)
	}
}

func TestUnitFlagCheckRejectsUnknownFlag(t *testing.T) {
	fs := unitFlagSet("serve")
	fs.SetOutput(&strings.Builder{})
	if err := fs.Parse([]string{"--no-such-flag", "1"}); err == nil {
		t.Fatal("an unknown flag was accepted")
	}
}
