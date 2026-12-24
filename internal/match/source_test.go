package match

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/rules"
)

// isoDateRe matches an ISO 8601 calendar date (YYYY-MM-DD).
var isoDateRe = regexp.MustCompile(`\b(\d{4})-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])\b`)

// readmeRulesetVersions extracts ruleset_version values from the README's
// "Shipped rule files" table (lines containing a backtick-quoted sepNN-vX.Y.Z).
func readmeRulesetVersions(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("`(sep[0-9]+-v[0-9]+\\.[0-9]+\\.[0-9]+)`")
	found := map[string]bool{}
	for _, m := range re.FindAllSubmatch(b, -1) {
		found[string(m[1])] = true
	}
	return found
}

// TestREADMERuleFilesTableMatchesShipped fails when the README's "Shipped rule
// files" table does not list exactly the ruleset versions present in rules/.
func TestREADMERuleFilesTableMatchesShipped(t *testing.T) {
	loaded, err := LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	readmeVersions := readmeRulesetVersions(t)
	for _, r := range loaded {
		if !readmeVersions[r.RulesetVersion] {
			t.Errorf("rule file %q (ruleset_version %q) is missing from the README's 'Shipped rule files' table",
				r.Source[:20], r.RulesetVersion)
		}
	}
	// Check the reverse: every version in the README must correspond to a shipped file.
	shipped := map[string]bool{}
	for _, r := range loaded {
		shipped[r.RulesetVersion] = true
	}
	for v := range readmeVersions {
		if !shipped[v] {
			t.Errorf("README lists ruleset_version %q but no rule file ships it", v)
		}
	}
}

// TestRuleFileSourceContainsVersionAndDate checks that every shipped rule
// file's source string names the same version that ruleset_version declares
// and contains at least one valid ISO date. This guards against copy-paste
// errors where a source comment is left pointing at the wrong spec version.
func TestRuleFileSourceContainsVersionAndDate(t *testing.T) {
	loaded, err := LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range loaded {
		r := r
		t.Run(r.RulesetVersion, func(t *testing.T) {
			// ruleset_version has the form "sepNNN-vX.Y.Z"; extract "X.Y.Z".
			parts := strings.SplitN(r.RulesetVersion, "-v", 2)
			if len(parts) != 2 {
				t.Fatalf("ruleset_version %q does not contain -v", r.RulesetVersion)
			}
			semver := parts[1] // e.g. "0.5.2"
			if !strings.Contains(r.Source, semver) {
				t.Errorf("source %q does not contain version %q from ruleset_version %q",
					r.Source, semver, r.RulesetVersion)
			}
			if !isoDateRe.MatchString(r.Source) {
				t.Errorf("source %q contains no ISO date (YYYY-MM-DD)", r.Source)
			}
		})
	}
}
