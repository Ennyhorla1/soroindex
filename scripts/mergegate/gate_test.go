package main

import (
	"strings"
	"testing"
	"time"
)

var (
	t0      = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	headSHA = "1111111111111111111111111111111111111111"
	oldSHA  = "0000000000000000000000000000000000000000"
	yes     = true
	no      = false
)

func testConfig() Config {
	return Config{
		Approvers:      []string{"ciscokwiz"},
		RequiredChecks: []string{"lint", "test", "build"},
		AdvisoryChecks: []string{"test-macos"},
		IgnoredChecks:  []string{"gate"},
		ProtectedPaths: []string{".github/", "scripts/mergegate/"},
		TrustedApp:     "github-actions",
	}
}

func green(names ...string) []CheckRun {
	var runs []CheckRun
	for i, n := range names {
		runs = append(runs, CheckRun{Name: n, Status: "completed", Conclusion: "success", StartedAt: t0.Add(time.Duration(i) * time.Minute), AppSlug: "github-actions"})
	}
	return runs
}

// base is a green, mergeable pull request whose head commit was made at t0
// minus a minute and whose first check run started at t0.
func base() Input {
	return Input{
		PR:             PullRequest{Number: 7, State: "open", HeadSHA: headSHA, Mergeable: &yes},
		HeadCommitDate: t0.Add(-time.Minute),
		CheckRuns:      green("lint", "test", "build"),
		Files:          []string{"internal/api/server.go"},
	}
}

func approveComment(user string, at time.Time) Comment {
	return Comment{User: user, Body: "/approve", CreatedAt: at}
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name       string
		edit       func(*Input)
		state      string
		merge      bool
		descHas    string
		approvedBy string
	}{
		{"no approval waits with checks green", func(*Input) {}, StatePending, false, "waiting for an approving review or /approve", ""},
		{"bare /approve from the maintainer after the checks started merges", func(in *Input) {
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, true, "approved", "ciscokwiz"},
		{"/approve login match ignores case", func(in *Input) {
			in.Comments = []Comment{approveComment("CiscoKwiz", t0.Add(time.Hour))}
		}, StateSuccess, true, "approved", "CiscoKwiz"},
		{"/approve with surrounding whitespace counts", func(in *Input) {
			in.Comments = []Comment{{User: "ciscokwiz", Body: "\n /approve \n", CreatedAt: t0.Add(time.Hour)}}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"/approve from anyone else is ignored", func(in *Input) {
			in.Comments = []Comment{approveComment("contributor", t0.Add(time.Hour)), approveComment("CELIAu1", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for an approving review", ""},
		{"/approve that is not bare is ignored", func(in *Input) {
			in.Comments = []Comment{
				{User: "ciscokwiz", Body: "/approve please", CreatedAt: t0.Add(time.Hour)},
				{User: "ciscokwiz", Body: "LGTM /approve", CreatedAt: t0.Add(time.Hour)},
				{User: "ciscokwiz", Body: "> /approve", CreatedAt: t0.Add(time.Hour)},
				{User: "ciscokwiz", Body: "/APPROVE", CreatedAt: t0.Add(time.Hour)},
			}
		}, StatePending, false, "waiting for an approving review", ""},
		{"/approve older than the latest commit is ignored", func(in *Input) {
			in.HeadCommitDate = t0.Add(2 * time.Hour)
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for an approving review", ""},
		{"/approve older than the first check run is ignored even with a backdated commit", func(in *Input) {
			in.HeadCommitDate = t0.Add(-24 * time.Hour) // committer date set in the past by the pusher
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(-time.Minute))}
		}, StatePending, false, "waiting for an approving review", ""},
		{"/approve at exactly the first check run is ignored", func(in *Input) {
			in.Comments = []Comment{approveComment("ciscokwiz", t0)}
		}, StatePending, false, "waiting for an approving review", ""},
		{"/approve with no check run on the head yet is ignored", func(in *Input) {
			in.CheckRuns = nil
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for: build, lint, test", ""},
		{"approving review on the head commit merges", func(in *Input) {
			in.Reviews = []Review{{User: "ciscokwiz", State: "APPROVED", CommitID: headSHA, SubmittedAt: t0.Add(time.Hour)}}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"approving review on an older commit is ignored", func(in *Input) {
			in.Reviews = []Review{{User: "ciscokwiz", State: "APPROVED", CommitID: oldSHA, SubmittedAt: t0.Add(time.Hour)}}
		}, StatePending, false, "waiting for an approving review", ""},
		{"approving review from a non-approver is ignored", func(in *Input) {
			in.Reviews = []Review{{User: "someone", State: "APPROVED", CommitID: headSHA, SubmittedAt: t0.Add(time.Hour)}}
		}, StatePending, false, "waiting for an approving review", ""},
		{"approval later replaced by changes requested is ignored", func(in *Input) {
			in.Reviews = []Review{
				{User: "ciscokwiz", State: "APPROVED", CommitID: headSHA, SubmittedAt: t0.Add(time.Hour)},
				{User: "ciscokwiz", State: "CHANGES_REQUESTED", CommitID: headSHA, SubmittedAt: t0.Add(2 * time.Hour)},
			}
		}, StatePending, false, "waiting for an approving review", ""},
		{"dismissed approval is ignored", func(in *Input) {
			in.Reviews = []Review{{User: "ciscokwiz", State: "DISMISSED", CommitID: headSHA, SubmittedAt: t0.Add(time.Hour)}}
		}, StatePending, false, "waiting for an approving review", ""},
		{"a comment review after an approval keeps the approval", func(in *Input) {
			in.Reviews = []Review{
				{User: "ciscokwiz", State: "APPROVED", CommitID: headSHA, SubmittedAt: t0.Add(time.Hour)},
				{User: "ciscokwiz", State: "COMMENTED", CommitID: headSHA, SubmittedAt: t0.Add(2 * time.Hour)},
			}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"a failed required check fails", func(in *Input) {
			in.CheckRuns[1].Conclusion = "failure"
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateFailure, false, "failed: test failure", ""},
		{"a skipped required check fails", func(in *Input) {
			in.CheckRuns[2].Conclusion = "skipped"
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateFailure, false, "failed: build skipped", ""},
		{"a missing required check waits", func(in *Input) {
			in.CheckRuns = in.CheckRuns[:2]
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for: build", ""},
		{"a running check waits", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "docs", Status: "in_progress", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for: docs", ""},
		{"a cancelled non-required check fails", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "tutorial", Status: "completed", Conclusion: "cancelled", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateFailure, false, "failed: tutorial cancelled", ""},
		{"a skipped non-required check does not block", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "deploy", Status: "completed", Conclusion: "skipped", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"an advisory check never blocks", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "test-macos", Status: "completed", Conclusion: "cancelled", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"the gate's own running job is ignored", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "gate", Status: "in_progress", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, true, "", "ciscokwiz"},
		{"a required check from another app does not count", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns[:2], CheckRun{Name: "build", Status: "completed", Conclusion: "success", StartedAt: t0, AppSlug: "some-other-app"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "waiting for: build", ""},
		{"a duplicate required name must pass in every run", func(in *Input) {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: "build", Status: "completed", Conclusion: "failure", StartedAt: t0, AppSlug: "github-actions"})
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateFailure, false, "failed: build failure", ""},
		{"an approved green workflow change gets success but is never merged", func(in *Input) {
			in.Files = append(in.Files, ".github/workflows/ci.yml")
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, false, "a maintainer merges it by hand", "ciscokwiz"},
		{"an unapproved workflow change waits", func(in *Input) {
			in.Files = append(in.Files, ".github/workflows/ci.yml")
		}, StatePending, false, "waiting for an approving review", ""},
		{"a failing workflow change fails", func(in *Input) {
			in.Files = append(in.Files, ".github/workflows/ci.yml")
			in.CheckRuns[0].Conclusion = "failure"
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateFailure, false, "failed: lint failure", ""},
		{"a change to the gate itself is never merged automatically", func(in *Input) {
			in.Files = []string{"scripts/mergegate/gate.go"}
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StateSuccess, false, "a maintainer merges it by hand", "ciscokwiz"},
		{"a draft waits", func(in *Input) {
			in.PR.Draft = true
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "draft", ""},
		{"a closed pull request is left alone", func(in *Input) {
			in.PR.State = "closed"
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "not open", ""},
		{"conflicts wait", func(in *Input) {
			in.PR.Mergeable = &no
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "conflicts", "ciscokwiz"},
		{"unknown mergeability waits", func(in *Input) {
			in.PR.Mergeable = nil
			in.Comments = []Comment{approveComment("ciscokwiz", t0.Add(time.Hour))}
		}, StatePending, false, "still computing", "ciscokwiz"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.edit(&in)
			v := Decide(testConfig(), in)
			if v.State != tc.state || v.Merge != tc.merge || v.ApprovedBy != tc.approvedBy {
				t.Fatalf("verdict = %+v, want state %s merge %v approvedBy %q", v, tc.state, tc.merge, tc.approvedBy)
			}
			if !strings.Contains(v.Description, tc.descHas) {
				t.Fatalf("description %q does not contain %q", v.Description, tc.descHas)
			}
			if len(v.Description) > 140 {
				t.Fatalf("description is %d characters; GitHub allows 140", len(v.Description))
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		ok   bool
	}{
		{"the test policy is valid", func(*Config) {}, true},
		{"no approvers is rejected", func(c *Config) { c.Approvers = nil }, false},
		{"no required checks is rejected", func(c *Config) { c.RequiredChecks = nil }, false},
		{"no trusted app is rejected", func(c *Config) { c.TrustedApp = "" }, false},
		{"a required check that is also advisory is rejected", func(c *Config) { c.AdvisoryChecks = append(c.AdvisoryChecks, "test") }, false},
		{"a required check that is also ignored is rejected", func(c *Config) { c.IgnoredChecks = append(c.IgnoredChecks, "lint") }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig()
			tc.edit(&c)
			if err := c.Validate(); (err == nil) != tc.ok {
				t.Fatalf("Validate() = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestCommittedPolicyIsValid(t *testing.T) {
	c, err := loadConfig("../../.github/merge-gate.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Approvers) != 1 || c.Approvers[0] != "ciscokwiz" {
		t.Fatalf("approvers = %v, want only ciscokwiz", c.Approvers)
	}
	for _, p := range []string{".github/", "scripts/mergegate/"} {
		if protectedFile(c, []string{p + "x"}) == "" {
			t.Fatalf("%s is not protected", p)
		}
	}
}

func TestListFitsAStatusDescription(t *testing.T) {
	var names []string
	for i := 0; i < 40; i++ {
		names = append(names, "a-long-check-name")
	}
	if got := list(names); got != "a-long-check-name" {
		t.Fatalf("duplicates not removed: %q", got)
	}
	names = names[:0]
	for i := 0; i < 40; i++ {
		names = append(names, strings.Repeat(string(rune('a'+i%26)), 10))
	}
	if got := list(names); len(got) > 110 {
		t.Fatalf("list is %d characters", len(got))
	}
}
