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

// rulesetVersionPartsRe is the ruleset_version convention of rules/schema.json,
// sep<N>-v<SEP version>[-r<revision>]: group 1 is the SEP version, group 2
// the optional revision of the rule file for that same SEP version.
var rulesetVersionPartsRe = regexp.MustCompile(`^sep[0-9]+-v([0-9]+\.[0-9]+\.[0-9]+)(?:-(r[0-9]+))?$`)

// readmeRulesetVersions extracts ruleset_version values from the README's
// "Shipped rule files" table (lines containing a backtick-quoted
// sepNN-vX.Y.Z, with an optional -rN revision).
func readmeRulesetVersions(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("`(sep[0-9]+-v[0-9]+\\.[0-9]+\\.[0-9]+(?:-r[0-9]+)?)`")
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
			// ruleset_version is "sepNNN-vX.Y.Z", or "sepNNN-vX.Y.Z-rN" for
			// revision N of the rule file for the same SEP version.
			m := rulesetVersionPartsRe.FindStringSubmatch(r.RulesetVersion)
			if m == nil {
				t.Fatalf("ruleset_version %q is not sep<N>-v<X.Y.Z>[-r<N>]", r.RulesetVersion)
			}
			semver, revision := m[1], m[2] // e.g. "0.1.2", "r1"
			if !strings.Contains(r.Source, semver) {
				t.Errorf("source %q does not contain version %q from ruleset_version %q",
					r.Source, semver, r.RulesetVersion)
			}
			// A revision changes the rules, not the SEP: the source must
			// say what the revision is.
			if revision != "" && !regexp.MustCompile(`\b`+revision+`\b`).MatchString(r.Source) {
				t.Errorf("source %q does not explain revision %q of ruleset_version %q",
					r.Source, revision, r.RulesetVersion)
			}
			if !isoDateRe.MatchString(r.Source) {
				t.Errorf("source %q contains no ISO date (YYYY-MM-DD)", r.Source)
			}
		})
	}
}
