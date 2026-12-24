package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// StatusContext is the commit status the gate posts. Branch rules can
// require it by this name.
const StatusContext = "auto-merge"

const (
	perPage         = 100
	maxPages        = 30 // 3,000 items per list is far beyond any pull request here
	maxResponseSize = 10 << 20
	requestTimeout  = 30 * time.Second
)

// errMergeRefused means GitHub declined the merge (branch rules, a changed
// head, conflicts). It is reported on the status, not treated as a crash.
var errMergeRefused = errors.New("merge refused")

// GitHub is a minimal REST client for the endpoints the gate uses.
type GitHub struct {
	BaseURL string // e.g. https://api.github.com
	Repo    string // owner/name
	Token   string
	HTTP    *http.Client
}

func (g *GitHub) do(ctx context.Context, method, path string, body, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(g.BaseURL, "/")+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }() // the body was read or is being discarded
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s %s: read body: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e) // a non-JSON error body leaves Message empty
		return resp.StatusCode, fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, e.Message)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: decode: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// pages fetches every page of a list endpoint. decode appends one page and
// returns how many items it held.
func (g *GitHub) pages(ctx context.Context, path string, decode func([]byte) (int, error)) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page <= maxPages; page++ {
		var raw json.RawMessage
		if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, perPage, page), nil, &raw); err != nil {
			return err
		}
		n, err := decode(raw)
		if err != nil {
			return fmt.Errorf("GET %s page %d: %w", path, page, err)
		}
		if n < perPage {
			return nil
		}
	}
	return fmt.Errorf("GET %s: more than %d pages", path, maxPages)
}

type apiPull struct {
	Number    int    `json:"number"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	Mergeable *bool  `json:"mergeable"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func (p apiPull) pr() PullRequest {
	return PullRequest{Number: p.Number, State: p.State, Draft: p.Draft, HeadSHA: p.Head.SHA, Mergeable: p.Mergeable}
}

// Pull reads one pull request. GitHub computes mergeability lazily, so a
// null answer is asked again a few times before it is reported as unknown.
func (g *GitHub) Pull(ctx context.Context, n int, wait time.Duration) (PullRequest, error) {
	var p apiPull
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", g.Repo, n), nil, &p); err != nil {
			return PullRequest{}, err
		}
		if p.Mergeable != nil || p.State != "open" {
			break
		}
		select {
		case <-ctx.Done():
			return PullRequest{}, ctx.Err()
		case <-time.After(wait):
		}
	}
	return p.pr(), nil
}

// OpenPullsWithHead lists the open pull requests whose head is sha. A
// workflow_run event from a fork carries no pull request numbers, so the
// gate finds them by head commit instead. An empty sha lists them all.
func (g *GitHub) OpenPullsWithHead(ctx context.Context, sha string) ([]int, error) {
	var out []int
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/pulls?state=open", g.Repo), func(b []byte) (int, error) {
		var ps []apiPull
		if err := json.Unmarshal(b, &ps); err != nil {
			return 0, err
		}
		for _, p := range ps {
			if sha == "" || p.Head.SHA == sha {
				out = append(out, p.Number)
			}
		}
		return len(ps), nil
	})
	return out, err
}

// Input fetches everything Decide reads for one pull request.
func (g *GitHub) Input(ctx context.Context, pr PullRequest) (Input, error) {
	in := Input{PR: pr}

	var commit struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s", g.Repo, url.PathEscape(pr.HeadSHA)), nil, &commit); err != nil {
		return Input{}, err
	}
	in.HeadCommitDate = commit.Commit.Committer.Date

	err := g.pages(ctx, fmt.Sprintf("/repos/%s/commits/%s/check-runs?filter=latest", g.Repo, url.PathEscape(pr.HeadSHA)), func(b []byte) (int, error) {
		var page struct {
			CheckRuns []struct {
				Name       string    `json:"name"`
				Status     string    `json:"status"`
				Conclusion string    `json:"conclusion"`
				StartedAt  time.Time `json:"started_at"`
				App        struct {
					Slug string `json:"slug"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return 0, err
		}
		for _, r := range page.CheckRuns {
			in.CheckRuns = append(in.CheckRuns, CheckRun{Name: r.Name, Status: r.Status, Conclusion: r.Conclusion, StartedAt: r.StartedAt, AppSlug: r.App.Slug})
		}
		return len(page.CheckRuns), nil
	})
	if err != nil {
		return Input{}, err
	}

	err = g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/reviews", g.Repo, pr.Number), func(b []byte) (int, error) {
		var page []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			State       string    `json:"state"`
			CommitID    string    `json:"commit_id"`
			SubmittedAt time.Time `json:"submitted_at"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return 0, err
		}
		for _, r := range page {
			in.Reviews = append(in.Reviews, Review{User: r.User.Login, State: r.State, CommitID: r.CommitID, SubmittedAt: r.SubmittedAt})
		}
		return len(page), nil
	})
	if err != nil {
		return Input{}, err
	}

	err = g.pages(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments", g.Repo, pr.Number), func(b []byte) (int, error) {
		var page []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return 0, err
		}
		for _, c := range page {
			in.Comments = append(in.Comments, Comment{User: c.User.Login, Body: c.Body, CreatedAt: c.CreatedAt})
		}
		return len(page), nil
	})
	if err != nil {
		return Input{}, err
	}

	err = g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/files", g.Repo, pr.Number), func(b []byte) (int, error) {
		var page []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return 0, err
		}
		for _, f := range page {
			in.Files = append(in.Files, f.Filename)
			if f.PreviousFilename != "" { // a rename out of a protected path still touches it
				in.Files = append(in.Files, f.PreviousFilename)
			}
		}
		return len(page), nil
	})
	if err != nil {
		return Input{}, err
	}
	return in, nil
}

// CurrentStatus returns the newest auto-merge status on sha, so an
// unchanged verdict is not posted again on every sweep (GitHub keeps at
// most 1,000 statuses per commit and context).
func (g *GitHub) CurrentStatus(ctx context.Context, sha string) (state, description string, err error) {
	var combined struct {
		Statuses []struct {
			Context     string `json:"context"`
			State       string `json:"state"`
			Description string `json:"description"`
		} `json:"statuses"`
	}
	if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/status", g.Repo, url.PathEscape(sha)), nil, &combined); err != nil {
		return "", "", err
	}
	for _, s := range combined.Statuses {
		if s.Context == StatusContext {
			return s.State, s.Description, nil
		}
	}
	return "", "", nil
}

// PostStatus sets the auto-merge status on sha.
func (g *GitHub) PostStatus(ctx context.Context, sha, state, description, targetURL string) error {
	body := map[string]string{"state": state, "context": StatusContext, "description": description}
	if targetURL != "" {
		body["target_url"] = targetURL
	}
	_, err := g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/statuses/%s", g.Repo, url.PathEscape(sha)), body, nil)
	return err
}

// Merge merges the pull request with a merge commit, so the original pull
// requests in a combined branch show as merged. Passing sha makes GitHub
// refuse if the head moved after the gate decided.
func (g *GitHub) Merge(ctx context.Context, n int, sha string) error {
	body := map[string]string{"merge_method": "merge", "sha": sha}
	code, err := g.do(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", g.Repo, n), body, nil)
	if err != nil && (code == http.StatusMethodNotAllowed || code == http.StatusConflict || code == http.StatusUnprocessableEntity || code == http.StatusForbidden) {
		return fmt.Errorf("%w: %w", errMergeRefused, err)
	}
	return err
}
