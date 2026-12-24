// Command mergegate posts the auto-merge commit status on pull requests and
// merges a pull request, with a merge commit, once every check has passed
// and a maintainer has approved it.
//
// It runs from .github/workflows/merge-gate.yml on workflow_run,
// issue_comment and schedule events, which run the default branch's copy of
// the workflow, never the pull request's (no pull_request_target). The
// policy is .github/merge-gate.json on the default branch; see Decide for
// the rules and MAINTAINING.md ("Merge gate") for operation.
//
//	go run ./scripts/mergegate -pr 123            # one pull request
//	go run ./scripts/mergegate -sha <head sha>    # pull requests with this head
//	go run ./scripts/mergegate -all               # every open pull request
//	go run ./scripts/mergegate -all -dry-run      # decide, print, change nothing
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mergegate: %v\n", err)
		os.Exit(1)
	}
}

type options struct {
	repo, sha, configPath, runURL, apiURL string
	pr                                    int
	all, dryRun                           bool
	mergeableWait                         time.Duration
}

func parse(args []string, getenv func(string) string) (options, error) {
	fs := flag.NewFlagSet("mergegate", flag.ContinueOnError)
	var o options
	fs.StringVar(&o.repo, "repo", getenv("GITHUB_REPOSITORY"), "owner/name")
	fs.IntVar(&o.pr, "pr", 0, "pull request number")
	fs.StringVar(&o.sha, "sha", "", "act on the open pull requests whose head is this commit")
	fs.BoolVar(&o.all, "all", false, "act on every open pull request")
	fs.StringVar(&o.configPath, "config", ".github/merge-gate.json", "policy file")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print verdicts; post nothing and merge nothing")
	fs.DurationVar(&o.mergeableWait, "mergeable-wait", 3*time.Second, "pause between reads while GitHub computes mergeability")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	o.apiURL = getenv("GITHUB_API_URL")
	if o.apiURL == "" {
		o.apiURL = "https://api.github.com"
	}
	if s, r, id := getenv("GITHUB_SERVER_URL"), getenv("GITHUB_REPOSITORY"), getenv("GITHUB_RUN_ID"); s != "" && r != "" && id != "" {
		o.runURL = s + "/" + r + "/actions/runs/" + id
	}
	modes := 0
	for _, set := range []bool{o.pr > 0, o.sha != "", o.all} {
		if set {
			modes++
		}
	}
	if modes != 1 {
		return options{}, errors.New("give exactly one of -pr, -sha or -all")
	}
	if o.repo == "" {
		return options{}, errors.New("-repo or GITHUB_REPOSITORY is required")
	}
	return o, nil
}

func loadConfig(path string) (Config, error) {
	b, err := os.ReadFile(filepath.Clean(path)) // #nosec G304 -- operator-supplied policy path on the default branch
	if err != nil {
		return Config{}, fmt.Errorf("read policy: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("parse policy %s: %w", path, err)
	}
	return c, c.Validate()
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	o, err := parse(args, getenv)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(o.configPath)
	if err != nil {
		return err
	}
	gh := &GitHub{BaseURL: o.apiURL, Repo: o.repo, Token: getenv("GH_TOKEN"), HTTP: &http.Client{}}

	numbers := []int{o.pr}
	if o.pr == 0 {
		if numbers, err = gh.OpenPullsWithHead(ctx, o.sha); err != nil {
			return err
		}
	}
	var failed []error
	for _, n := range numbers {
		if err := gate(ctx, gh, cfg, o, n, out); err != nil {
			failed = append(failed, fmt.Errorf("#%d: %w", n, err))
		}
	}
	return errors.Join(failed...)
}

// gate decides one pull request, posts the status if it changed, and merges
// when the verdict says so. A refused merge is reported on the status and
// in the log; it is not an error, because the next event retries it.
func gate(ctx context.Context, gh *GitHub, cfg Config, o options, n int, out io.Writer) error {
	pr, err := gh.Pull(ctx, n, o.mergeableWait)
	if err != nil {
		return err
	}
	if pr.State != "open" { // closed or merged since it was listed
		_, _ = fmt.Fprintf(out, "#%d %s: skipped: not open\n", n, shortSHA(pr.HeadSHA)) // log line; a failed write is not actionable
		return nil
	}
	in, err := gh.Input(ctx, pr)
	if err != nil {
		return err
	}
	v := Decide(cfg, in)
	_, _ = fmt.Fprintf(out, "#%d %s: %s: %s\n", n, shortSHA(pr.HeadSHA), v.State, v.Description) // log line; a failed write is not actionable
	if o.dryRun {
		return nil
	}
	state, desc, err := gh.CurrentStatus(ctx, pr.HeadSHA)
	if err != nil {
		return err
	}
	if state != v.State || desc != v.Description {
		if err := gh.PostStatus(ctx, pr.HeadSHA, v.State, v.Description, o.runURL); err != nil {
			return err
		}
	}
	if !v.Merge {
		return nil
	}
	err = gh.Merge(ctx, n, pr.HeadSHA)
	if errors.Is(err, errMergeRefused) {
		_, _ = fmt.Fprintf(out, "::warning::#%d: %v\n", n, err) // log line; a failed write is not actionable
		return gh.PostStatus(ctx, pr.HeadSHA, StateError, truncate("GitHub refused the merge: "+err.Error(), 140), o.runURL)
	}
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "#%d merged with a merge commit (approved by @%s)\n", n, v.ApprovedBy) // log line
	return nil
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}
