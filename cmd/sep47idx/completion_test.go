package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// completionScript runs `completion <shell>` and returns the script.
func completionScript(t *testing.T, shell string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := run([]string{"completion", shell}, &out, &stderr); code != exitOK {
		t.Fatalf("completion %s exited %d: %s", shell, code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("completion %s wrote stderr: %s", shell, stderr.String())
	}
	return out.String()
}

// writeScript saves a generated script for a shell to run.
func writeScript(t *testing.T, shell string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sep47idx."+shell)
	if err := os.WriteFile(path, []byte(completionScript(t, shell)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func lookShell(t *testing.T, shell string) string {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s is not installed; the script text is still checked by TestCompletionScriptsNameEveryCommandAndFlag", shell)
	}
	return path
}

func TestEveryCommandExposesExactlyOneFlagSet(t *testing.T) {
	for _, name := range commandNames() {
		t.Run(name+" defines its flags through newFlagSet", func(t *testing.T) {
			fs, err := commandFlags(name)
			if err != nil {
				t.Fatal(err)
			}
			if fs.Name() != name {
				t.Errorf("flag set is named %q, want %q", fs.Name(), name)
			}
		})
	}
	if _, err := commandFlags("no-such-command"); err == nil {
		t.Error("commandFlags accepted an unknown command")
	}
}

func TestEnumFlagsAreTheValidatedSets(t *testing.T) {
	for _, n := range enumValues("network") {
		if _, err := config.NetworkByName(n); err != nil {
			t.Errorf("completion offers network %q, which --network refuses: %v", n, err)
		}
	}
	if !slices.Equal(enumValues("tier"), store.Tiers()) || !slices.Equal(enumValues("kind"), store.Kinds()) {
		t.Errorf("tier/kind completion %v/%v differs from the store's %v/%v", enumValues("tier"), enumValues("kind"), store.Tiers(), store.Kinds())
	}
	if enumValues("db") != nil {
		t.Error("a free-form flag was given enumerated values")
	}
}

// TestCompletionScriptsNameEveryCommandAndFlag reads each script's text, so
// it runs even where a shell is missing.
func TestCompletionScriptsNameEveryCommandAndFlag(t *testing.T) {
	spec, err := completionSpec()
	if err != nil {
		t.Fatal(err)
	}
	if len(spec) != len(commands) {
		t.Fatalf("completion covers %d commands, the table has %d", len(spec), len(commands))
	}
	scripts := map[string]string{}
	for _, shell := range completionShells() {
		scripts[shell] = completionScript(t, shell)
	}
	for _, c := range spec {
		for _, f := range c.Flags {
			t.Run(c.Name+" --"+f.Name+" appears in every script", func(t *testing.T) {
				want := map[string]string{
					"bash": "--" + f.Name,
					"zsh":  "'--" + f.Name,
					"fish": fmt.Sprintf("__fish_seen_subcommand_from %s' -l %s ", c.Name, f.Name),
				}
				for shell, needle := range want {
					section := scripts[shell]
					switch shell {
					case "bash":
						section = between(t, section, "\n    "+c.Name+")\n", "\n        ;;\n")
					case "zsh":
						section = between(t, section, "\n    ("+c.Name+")\n", "\n      ;;\n")
					}
					if !strings.Contains(section, needle) {
						t.Errorf("%s script lacks %q for %s", shell, needle, c.Name)
					}
					for _, v := range f.Values {
						if !strings.Contains(section, v) {
							t.Errorf("%s script lacks value %q of --%s for %s", shell, v, f.Name, c.Name)
						}
					}
				}
			})
		}
	}
}

// between returns the text after the first start and before the next end.
func between(t *testing.T, s, start, end string) string {
	t.Helper()
	_, after, ok := strings.Cut(s, start)
	if !ok {
		t.Fatalf("missing %q", start)
	}
	section, _, ok := strings.Cut(after, end)
	if !ok {
		t.Fatalf("no %q after %q", end, start)
	}
	return section
}

// bashCases are completions to request, each a command line whose last word
// is the word being completed, and the replies bash must give.
type bashCase struct {
	words []string
	want  []string
}

func bashCases(t *testing.T) []bashCase {
	t.Helper()
	spec, err := completionSpec()
	if err != nil {
		t.Fatal(err)
	}
	top := []string{"help"}
	var cases []bashCase
	for _, c := range spec {
		top = append(top, c.Name)
		var flags []string
		for _, f := range c.Flags {
			flags = append(flags, "--"+f.Name)
			if len(f.Values) > 0 {
				cases = append(cases,
					bashCase{[]string{"sep47idx", c.Name, "--" + f.Name, ""}, f.Values},
					bashCase{[]string{"sep47idx", c.Name, "--" + f.Name, "=", ""}, f.Values},
					bashCase{[]string{"sep47idx", c.Name, "--" + f.Name, "="}, f.Values})
			}
		}
		cases = append(cases, bashCase{[]string{"sep47idx", c.Name, "--"}, flags})
		if len(c.ArgValues) > 0 {
			cases = append(cases, bashCase{[]string{"sep47idx", c.Name, ""}, c.ArgValues})
		}
	}
	sort.Strings(top)
	return append(cases, bashCase{[]string{"sep47idx", ""}, top})
}

func TestBashCompletionOffersEveryCommandFlagAndValue(t *testing.T) {
	bash := lookShell(t, "bash")
	script := writeScript(t, "bash")
	cases := bashCases(t)
	var driver strings.Builder
	driver.WriteString("source \"$1\"\n")
	for _, c := range cases {
		quoted := make([]string, len(c.words))
		for i, w := range c.words {
			quoted[i] = "'" + w + "'"
		}
		fmt.Fprintf(&driver, "COMP_WORDS=(%s); COMP_CWORD=%d; _sep47idx; echo \"${COMPREPLY[*]}\"\n", strings.Join(quoted, " "), len(c.words)-1)
	}
	// The driver goes to bash as a file, not as one -c argument: with one
	// line per case it is several kilobytes, and on Windows such a long
	// argument reached Git's bash cut short ("unexpected EOF while looking
	// for matching `''"), which failed the test for no fault in the script.
	driverPath := filepath.Join(t.TempDir(), "driver.bash")
	if err := os.WriteFile(driverPath, []byte(driver.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "--norc", "--noprofile", driverPath, script) // #nosec G204 -- the test's own generated script
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(cases) {
		t.Fatalf("got %d reply lines for %d cases:\n%s", len(lines), len(cases), out)
	}
	for i, c := range cases {
		got := strings.Fields(lines[i])
		sort.Strings(got)
		want := slices.Clone(c.want)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			t.Errorf("completing %q offered %v, want %v", c.words, got, want)
		}
	}
}

func TestFishCompletionOffersFlagsAndValues(t *testing.T) {
	fish := lookShell(t, "fish")
	script := writeScript(t, "fish")
	spec, err := completionSpec()
	if err != nil {
		t.Fatal(err)
	}
	complete := func(line string) []string {
		cmd := exec.Command(fish, "--no-config", "-c", "source $argv[1]; complete -C $argv[2]", script, line) // #nosec G204 -- the test's own generated script
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fish: %v\n%s", err, out)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if word, _, _ := strings.Cut(l, "\t"); word != "" {
				got = append(got, word)
			}
		}
		sort.Strings(got)
		return got
	}
	for _, c := range spec {
		var flags []string
		for _, f := range c.Flags {
			flags = append(flags, "--"+f.Name)
			if len(f.Values) > 0 {
				want := slices.Clone(f.Values)
				sort.Strings(want)
				if got := complete("sep47idx " + c.Name + " --" + f.Name + " "); !slices.Equal(got, want) {
					t.Errorf("fish: %s --%s offered %v, want %v", c.Name, f.Name, got, want)
				}
			}
		}
		sort.Strings(flags)
		if got := complete("sep47idx " + c.Name + " --"); !slices.Equal(got, flags) {
			t.Errorf("fish: %s -- offered %v, want %v", c.Name, got, flags)
		}
	}
	if got := complete("sep47idx completion "); !slices.Equal(got, completionShells()) {
		t.Errorf("fish: completion offered %v, want %v", got, completionShells())
	}
}

func TestZshCompletionParses(t *testing.T) {
	zsh := lookShell(t, "zsh")
	script := writeScript(t, "zsh")
	if out, err := exec.Command(zsh, "-n", script).CombinedOutput(); err != nil { // #nosec G204 -- the test's own generated script
		t.Fatalf("zsh -n: %v\n%s", err, out)
	}
}

func TestZshDescriptionsEscapeArgumentsSyntax(t *testing.T) {
	got := zshDescription(`a [b] c: d\e`)
	if want := `a \[b\] c\: d\\e`; got != want {
		t.Errorf("zshDescription = %q, want %q", got, want)
	}
	if got := zshQuote("it's"); got != `'it'\''s'` {
		t.Errorf("zshQuote = %s", got)
	}
	if got := fishQuote(`it's \`); got != `'it\'s \\'` {
		t.Errorf("fishQuote = %s", got)
	}
}

func TestCompletionRefusesUnsafeWords(t *testing.T) {
	bad := []completionCommand{{Name: "query", Flags: []flagInfo{{Name: "tier", Values: []string{"a b"}}}}}
	for shell, write := range shellWriters {
		if err := write(&bytes.Buffer{}, bad); err == nil {
			t.Errorf("%s: a value with a space was embedded in the script", shell)
		}
	}
}

func TestCompletionShellArgument(t *testing.T) {
	cases := []struct {
		name string
		args []string
		code int
	}{
		{"flag before the shell", []string{"--json", "bash"}, exitOK},
		{"no shell", []string{}, exitError},
		{"two shells", []string{"bash", "zsh"}, exitError},
		{"an unsupported shell", []string{"powershell"}, exitError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if code := run(append([]string{"completion"}, tc.args...), &out, &stderr); code != tc.code {
				t.Errorf("exit = %d, want %d (stderr %q)", code, tc.code, stderr.String())
			}
			if tc.code != exitOK && out.Len() != 0 {
				t.Errorf("a failed run wrote a script: %q", out.String())
			}
		})
	}
}
