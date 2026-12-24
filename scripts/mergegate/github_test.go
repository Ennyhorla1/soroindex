package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHub serves the endpoints the gate reads for one open pull request
// (#7, head headSHA) and records what the gate posts.
type fakeGitHub struct {
	mu          sync.Mutex
	comments    []map[string]any
	files       []string
	mergeStatus int // HTTP status for the merge call; 0 means 200
	statusNow   map[string]string
	posted      []map[string]string
	merges      []map[string]string
}

func (f *fakeGitHub) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Error(err)
		}
	}
	pull := map[string]any{"number": 7, "state": "open", "draft": false, "mergeable": true, "head": map[string]any{"sha": headSHA}}
	mux.HandleFunc("GET /repos/o/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		other := map[string]any{"number": 8, "state": "open", "head": map[string]any{"sha": oldSHA}}
		if r.URL.Query().Get("page") != "1" {
			write(w, []any{})
			return
		}
		write(w, []any{other, pull})
	})
	mux.HandleFunc("GET /repos/o/r/pulls/7", func(w http.ResponseWriter, _ *http.Request) { write(w, pull) })
	// #8 is listed as open but was closed before the gate read it.
	mux.HandleFunc("GET /repos/o/r/pulls/8", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"number": 8, "state": "closed", "head": map[string]any{"sha": oldSHA}})
	})
	mux.HandleFunc("GET /repos/o/r/commits/"+headSHA, func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"commit": map[string]any{"committer": map[string]any{"date": t0.Add(-time.Minute)}}})
	})
	mux.HandleFunc("GET /repos/o/r/commits/"+headSHA+"/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter") != "latest" {
			t.Errorf("check runs read without filter=latest: %s", r.URL)
		}
		var runs []any
		for _, n := range []string{"lint", "test", "build"} {
			runs = append(runs, map[string]any{"name": n, "status": "completed", "conclusion": "success", "started_at": t0, "app": map[string]any{"slug": "github-actions"}})
		}
		write(w, map[string]any{"total_count": len(runs), "check_runs": runs})
	})
	mux.HandleFunc("GET /repos/o/r/pulls/7/reviews", func(w http.ResponseWriter, _ *http.Request) { write(w, []any{}) })
	mux.HandleFunc("GET /repos/o/r/issues/7/comments", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		write(w, f.comments)
	})
	mux.HandleFunc("GET /repos/o/r/pulls/7/files", func(w http.ResponseWriter, _ *http.Request) {
		var out []any
		for _, name := range f.files {
			out = append(out, map[string]any{"filename": name})
		}
		write(w, out)
	})
	mux.HandleFunc("GET /repos/o/r/commits/"+headSHA+"/status", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var st []any
		if f.statusNow != nil {
			st = append(st, f.statusNow)
		}
		write(w, map[string]any{"statuses": st})
	})
	mux.HandleFunc("POST /repos/o/r/statuses/"+headSHA, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("status posted without the token")
		}
		f.mu.Lock()
		f.posted = append(f.posted, body)
		f.statusNow = map[string]string{"context": body["context"], "state": body["state"], "description": body["description"]}
		f.mu.Unlock()
		write(w, body)
	})
	mux.HandleFunc("PUT /repos/o/r/pulls/7/merge", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		f.merges = append(f.merges, body)
		code := f.mergeStatus
		f.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			write(w, map[string]string{"message": "Repository rule violations found"})
			return
		}
		write(w, map[string]any{"merged": true})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})
	return mux
}

func runGate(t *testing.T, f *fakeGitHub, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	policy := filepath.Join(t.TempDir(), "policy.json")
	b, err := json.Marshal(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, b, 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GITHUB_API_URL": srv.URL, "GITHUB_REPOSITORY": "o/r", "GH_TOKEN": "tok",
		"GITHUB_SERVER_URL": "https://github.com", "GITHUB_RUN_ID": "42"}
	var out bytes.Buffer
	err = run(context.Background(), append(args, "-config", policy, "-mergeable-wait", "1ms"), func(k string) string { return env[k] }, &out)
	return out.String(), err
}

func TestGateMergesAForkPullRequestFoundByHeadSHA(t *testing.T) {
	f := &fakeGitHub{comments: []map[string]any{{"user": map[string]any{"login": "ciscokwiz"}, "body": "/approve", "created_at": t0.Add(time.Hour)}}}
	out, err := runGate(t, f, "-sha", headSHA)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.posted) != 1 || f.posted[0]["state"] != StateSuccess || f.posted[0]["context"] != StatusContext {
		t.Fatalf("posted %v, want one auto-merge success", f.posted)
	}
	if f.posted[0]["target_url"] != "https://github.com/o/r/actions/runs/42" {
		t.Fatalf("target_url = %q", f.posted[0]["target_url"])
	}
	if len(f.merges) != 1 || f.merges[0]["merge_method"] != "merge" || f.merges[0]["sha"] != headSHA {
		t.Fatalf("merges %v, want one merge commit pinned to the head", f.merges)
	}
	if !strings.Contains(out, "#7 merged with a merge commit (approved by @ciscokwiz)") {
		t.Fatalf("log:\n%s", out)
	}
}

func TestGateDoesNotRepostAnUnchangedStatus(t *testing.T) {
	f := &fakeGitHub{}
	if _, err := runGate(t, f, "-pr", "7"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGate(t, f, "-pr", "7"); err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 1 || f.posted[0]["state"] != StatePending {
		t.Fatalf("posted %v, want one pending status across two sweeps", f.posted)
	}
	if len(f.merges) != 0 {
		t.Fatalf("merged without approval: %v", f.merges)
	}
}

func TestGateReportsARefusedMergeOnTheStatus(t *testing.T) {
	f := &fakeGitHub{mergeStatus: http.StatusMethodNotAllowed,
		comments: []map[string]any{{"user": map[string]any{"login": "ciscokwiz"}, "body": "/approve", "created_at": t0.Add(time.Hour)}}}
	out, err := runGate(t, f, "-pr", "7")
	if err != nil {
		t.Fatalf("a refused merge must not fail the job: %v", err)
	}
	last := f.posted[len(f.posted)-1]
	if last["state"] != StateError || !strings.Contains(last["description"], "GitHub refused the merge") || len(last["description"]) > 140 {
		t.Fatalf("last status %v", last)
	}
	if !strings.Contains(out, "::warning::#7") {
		t.Fatalf("no workflow warning in:\n%s", out)
	}
}

func TestGateNeverMergesAProtectedPathChange(t *testing.T) {
	f := &fakeGitHub{files: []string{".github/workflows/ci.yml"},
		comments: []map[string]any{{"user": map[string]any{"login": "ciscokwiz"}, "body": "/approve", "created_at": t0.Add(time.Hour)}}}
	if _, err := runGate(t, f, "-pr", "7"); err != nil {
		t.Fatal(err)
	}
	if len(f.merges) != 0 || f.posted[0]["state"] != StateSuccess || !strings.Contains(f.posted[0]["description"], "merges it by hand") {
		t.Fatalf("merges %v, posted %v; want success posted and no merge", f.merges, f.posted)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	f := &fakeGitHub{comments: []map[string]any{{"user": map[string]any{"login": "ciscokwiz"}, "body": "/approve", "created_at": t0.Add(time.Hour)}}}
	out, err := runGate(t, f, "-all", "-dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 0 || len(f.merges) != 0 {
		t.Fatalf("dry run posted %v merged %v", f.posted, f.merges)
	}
	if !strings.Contains(out, "#7 1111111: success") || !strings.Contains(out, "#8 0000000: skipped: not open") {
		t.Fatalf("dry run log:\n%s", out)
	}
}

func TestParseNeedsExactlyOneMode(t *testing.T) {
	env := func(k string) string { return map[string]string{"GITHUB_REPOSITORY": "o/r"}[k] }
	for _, args := range [][]string{{}, {"-pr", "1", "-all"}, {"-sha", "x", "-pr", "2"}} {
		if _, err := parse(args, env); err == nil {
			t.Errorf("parse(%v) accepted", args)
		}
	}
	if _, err := parse([]string{"-all"}, func(string) string { return "" }); err == nil {
		t.Error("parse accepted a missing repository")
	}
	if o, err := parse([]string{"-pr", "3"}, env); err != nil || o.pr != 3 || o.apiURL != "https://api.github.com" {
		t.Errorf("parse -pr 3 = %+v, %v", o, err)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate(strings.Repeat("x", 200), 140); len(got) != 140 || !strings.HasSuffix(got, "...") {
		t.Fatalf("truncate = %d chars", len(got))
	}
	if got := truncate("short", 140); got != "short" {
		t.Fatal(got)
	}
	if got := shortSHA(headSHA); got != "1111111" {
		t.Fatal(got)
	}
}
