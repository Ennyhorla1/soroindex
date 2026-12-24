package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Config is the gate's policy, read from .github/merge-gate.json on the
// default branch. A pull request cannot change the policy it is judged by:
// the workflow checks out the default branch, and a pull request touching a
// protected path is never merged automatically.
type Config struct {
	// Approvers are the GitHub logins whose approving review or bare
	// "/approve" comment counts. Matching ignores case, as GitHub does.
	Approvers []string `json:"approvers"`
	// RequiredChecks must each appear on the head commit as a GitHub Actions
	// check run, and every run with that name must have succeeded.
	RequiredChecks []string `json:"required_checks"`
	// AdvisoryChecks run but never block, whatever their result.
	AdvisoryChecks []string `json:"advisory_checks"`
	// IgnoredChecks are not considered at all: the gate's own job, which is
	// still running while it decides.
	IgnoredChecks []string `json:"ignored_checks"`
	// ProtectedPaths are path prefixes a pull request may change only with a
	// maintainer merging it by hand.
	ProtectedPaths []string `json:"protected_paths"`
	// TrustedApp is the app slug whose check runs count, so a third-party
	// app cannot satisfy a required check by reusing its name.
	TrustedApp string `json:"trusted_app"`
}

// Validate rejects a policy that could approve everything or nothing.
func (c Config) Validate() error {
	if len(c.Approvers) == 0 {
		return fmt.Errorf("config: approvers is empty")
	}
	if len(c.RequiredChecks) == 0 {
		return fmt.Errorf("config: required_checks is empty")
	}
	if c.TrustedApp == "" {
		return fmt.Errorf("config: trusted_app is empty")
	}
	for _, name := range c.RequiredChecks {
		if slices.Contains(c.AdvisoryChecks, name) || slices.Contains(c.IgnoredChecks, name) {
			return fmt.Errorf("config: required check %q is also advisory or ignored", name)
		}
	}
	return nil
}

// PullRequest is the part of a pull request the gate reads.
type PullRequest struct {
	Number  int
	State   string // "open" or "closed"
	Draft   bool
	HeadSHA string
	// Mergeable is nil while GitHub is still computing it.
	Mergeable *bool
}

// CheckRun is one check run on the head commit.
type CheckRun struct {
	Name       string
	Status     string // queued, in_progress, completed
	Conclusion string // success, failure, neutral, cancelled, skipped, timed_out, action_required, ...
	StartedAt  time.Time
	AppSlug    string
}

// Review is one pull request review.
type Review struct {
	User        string
	State       string // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED
	CommitID    string
	SubmittedAt time.Time
}

// Comment is one issue comment on the pull request.
type Comment struct {
	User      string
	Body      string
	CreatedAt time.Time
}

// Input is everything the decision needs, fetched before deciding so the
// decision itself is a pure function the self-test can drive.
type Input struct {
	PR PullRequest
	// HeadCommitDate is the head commit's committer date. It is set by
	// whoever made the commit, so it is never trusted alone (see Decide).
	HeadCommitDate time.Time
	CheckRuns      []CheckRun
	Reviews        []Review
	Comments       []Comment
	Files          []string
}

// Status states, as the GitHub commit status API names them.
const (
	StatePending = "pending"
	StateSuccess = "success"
	StateFailure = "failure"
	StateError   = "error"
)

// Verdict is what the gate posts as the auto-merge status, and whether it
// merges.
type Verdict struct {
	State       string
	Description string
	Merge       bool
	ApprovedBy  string
}

// okConclusions are the conclusions that do not block for a check that is
// not required. A required check must be exactly "success".
var okConclusions = []string{"success", "neutral", "skipped"}

// Decide applies the policy. It never merges unless every check has passed
// and an approver approved after the head commit's checks began. A pull
// request that changes a protected path gets the same checks and the same
// approval rule, and a success status when both are met, but it is never
// merged here: a maintainer merges it by hand. Posting success keeps it
// mergeable when auto-merge is a required check.
func Decide(c Config, in Input) Verdict {
	if in.PR.State != "open" {
		return Verdict{State: StatePending, Description: "pull request is not open"}
	}
	if in.PR.Draft {
		return Verdict{State: StatePending, Description: "draft: mark it ready for review first"}
	}
	if v, ok := checkVerdict(c, in.CheckRuns); !ok {
		return v
	}
	approver := approvedBy(c, in)
	if approver == "" {
		return Verdict{State: StatePending, Description: "checks passed; waiting for an approving review or /approve from @" + strings.Join(c.Approvers, ", @")}
	}
	if in.PR.Mergeable == nil {
		return Verdict{State: StatePending, Description: "approved by @" + approver + "; GitHub is still computing mergeability", ApprovedBy: approver}
	}
	if !*in.PR.Mergeable {
		return Verdict{State: StatePending, Description: "approved by @" + approver + " but has conflicts with the base branch", ApprovedBy: approver}
	}
	if p := protectedFile(c, in.Files); p != "" {
		return Verdict{State: StateSuccess, Description: truncate("checks passed and @"+approver+" approved; changes "+p+", so a maintainer merges it by hand", 140), ApprovedBy: approver}
	}
	return Verdict{State: StateSuccess, Description: "all checks passed and @" + approver + " approved; merging", Merge: true, ApprovedBy: approver}
}

func protectedFile(c Config, files []string) string {
	for _, f := range files {
		for _, p := range c.ProtectedPaths {
			if strings.HasPrefix(f, p) {
				return f
			}
		}
	}
	return ""
}

// checkVerdict returns ok=true only when every counted check run has
// finished without blocking and every required check succeeded.
func checkVerdict(c Config, runs []CheckRun) (Verdict, bool) {
	seen := map[string]bool{}
	var failed, waiting []string
	for _, r := range runs {
		if r.AppSlug != c.TrustedApp || slices.Contains(c.IgnoredChecks, r.Name) || slices.Contains(c.AdvisoryChecks, r.Name) {
			continue
		}
		required := slices.Contains(c.RequiredChecks, r.Name)
		if required {
			seen[r.Name] = true
		}
		switch {
		case r.Status != "completed":
			waiting = append(waiting, r.Name)
		case required && r.Conclusion != "success":
			failed = append(failed, r.Name+" "+r.Conclusion)
		case !required && !slices.Contains(okConclusions, r.Conclusion):
			failed = append(failed, r.Name+" "+r.Conclusion)
		}
	}
	for _, name := range c.RequiredChecks {
		if !seen[name] {
			waiting = append(waiting, name)
		}
	}
	if len(failed) > 0 {
		return Verdict{State: StateFailure, Description: "failed: " + list(failed)}, false
	}
	if len(waiting) > 0 {
		return Verdict{State: StatePending, Description: "waiting for: " + list(waiting)}, false
	}
	return Verdict{}, true
}

// approvedBy returns the approver whose approval counts, or "".
//
// A review counts when its newest state from that approver is APPROVED and
// it was given on the head commit. A comment counts when its body is exactly
// "/approve" and it was written after both the head commit's committer date
// and the first check run on the head commit. The committer date alone could
// be backdated by whoever pushed; the check-run start time is set by GitHub,
// so an approval written before the newest code was even tested never
// counts.
func approvedBy(c Config, in Input) string {
	isApprover := func(login string) bool {
		return slices.ContainsFunc(c.Approvers, func(a string) bool { return strings.EqualFold(a, login) })
	}

	latest := map[string]Review{}
	for _, r := range in.Reviews {
		if !isApprover(r.User) || (r.State != "APPROVED" && r.State != "CHANGES_REQUESTED" && r.State != "DISMISSED") {
			continue
		}
		if prev, ok := latest[strings.ToLower(r.User)]; !ok || !r.SubmittedAt.Before(prev.SubmittedAt) {
			latest[strings.ToLower(r.User)] = r
		}
	}
	users := make([]string, 0, len(latest))
	for u := range latest {
		users = append(users, u)
	}
	sort.Strings(users)
	for _, u := range users {
		if r := latest[u]; r.State == "APPROVED" && r.CommitID == in.PR.HeadSHA {
			return r.User
		}
	}

	firstCheck := time.Time{}
	for _, r := range in.CheckRuns {
		if r.AppSlug != c.TrustedApp || r.StartedAt.IsZero() {
			continue
		}
		if firstCheck.IsZero() || r.StartedAt.Before(firstCheck) {
			firstCheck = r.StartedAt
		}
	}
	if firstCheck.IsZero() {
		return "" // nothing has run on this commit yet, so nothing can be approved
	}
	after := firstCheck
	if in.HeadCommitDate.After(after) {
		after = in.HeadCommitDate
	}
	for _, cm := range in.Comments {
		if isApprover(cm.User) && strings.TrimSpace(cm.Body) == "/approve" && cm.CreatedAt.After(after) {
			return cm.User
		}
	}
	return ""
}

// list joins names for a status description, which GitHub caps at 140
// characters.
func list(names []string) string {
	sort.Strings(names)
	names = slices.Compact(names)
	s := strings.Join(names, ", ")
	if len(s) > 110 {
		s = s[:107] + "..."
	}
	return s
}
