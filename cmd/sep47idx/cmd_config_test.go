package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sep47idx.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runCfg(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	// Environment variables override a file at startup, so a stray one must
	// not change what these tests check.
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); strings.HasPrefix(k, "SEP47IDX_") {
			t.Setenv(k, "")
		}
	}
	var o, e bytes.Buffer
	code = run(append([]string{"config", "check"}, args...), &o, &e)
	return code, o.String(), e.String()
}

func TestConfigCheck(t *testing.T) {
	valid := `{"network":"testnet","db":"/var/lib/x/testnet.db","rpc-url":"https://rpc.example/","rpc-header-name":"Authorization","rpc-header-value":"Bearer hunter2","rate-limit":50,"cache-max-age":"30s"}`
	t.Run("a valid file prints the effective settings with the header value redacted", func(t *testing.T) {
		code, out, errOut := runCfg(t, writeCfg(t, valid))
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		for _, want := range []string{"OK (checked for serve)", "/var/lib/x/testnet.db", "rate-limit", "50", "cache-max-age", "30s", "Authorization", "[redacted]"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "hunter2") {
			t.Fatalf("secret leaked:\n%s", out)
		}
	})
	t.Run("--json prints the same settings as JSON without the secret", func(t *testing.T) {
		code, out, errOut := runCfg(t, "--json", writeCfg(t, valid))
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		var got effectiveConfig
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v:\n%s", err, out)
		}
		if got.Serve == nil || got.Serve.RateLimit != 50 || got.RPC.HeaderValue != redacted || got.Networks[0].DB != "/var/lib/x/testnet.db" {
			t.Fatalf("unexpected %+v", got)
		}
		if strings.Contains(out, "hunter2") {
			t.Fatalf("secret leaked:\n%s", out)
		}
	})
	t.Run("the file may come after the flags", func(t *testing.T) {
		if code, _, errOut := runCfg(t, "--for", "sync", writeCfg(t, `{"follow":true,"interval":"10s","max-wasm-bytes":"4MiB"}`)); code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut)
		}
	})
	t.Run("sync limits are printed for a sync file", func(t *testing.T) {
		_, out, _ := runCfg(t, "--for", "sync", writeCfg(t, `{"max-wasm-bytes":"4MiB"}`))
		if !strings.Contains(out, "limits") || !strings.Contains(out, "wasm 4MiB") {
			t.Fatalf("no limits:\n%s", out)
		}
	})
	t.Run("multi-network settings list each network", func(t *testing.T) {
		_, out, errOut := runCfg(t, writeCfg(t, `{"db":"mainnet=/m.db,testnet=/t.db","rpc-url":"mainnet=https://m.example,testnet=https://t.example"}`))
		if !strings.Contains(out, "mainnet") || !strings.Contains(out, "/t.db") {
			t.Fatalf("%s %s", out, errOut)
		}
	})

	for _, tc := range []struct {
		name, body string
		args       []string
		want       string
	}{
		{"an unknown key names its line", "{\n  \"network\": \"testnet\",\n  \"rate-limt\": 5\n}\n", nil, ":3:3: unknown key \"rate-limt\""},
		{"a syntax error names its line", "{\n  \"network\": \"testnet\"\n  \"db\": \"x\"\n}\n", nil, ":3:"},
		{"a bad network is the startup error", `{"network":"moon"}`, nil, "unknown network"},
		{"a negative rate limit is rejected", `{"rate-limit":-1}`, nil, "rate-limit"},
		{"a negative cache age is rejected", `{"cache-max-age":"-5s"}`, nil, "cache-max-age"},
		{"an out-of-range limit is rejected", `{"max-wasm-bytes":"1GiB"}`, []string{"--for", "sync"}, "max-wasm-bytes"},
		{"a limit in a serve file is an unknown key", `{"max-wasm-bytes":"4MiB"}`, nil, "unknown key"},
		{"a header name without a value is rejected", `{"rpc-header-name":"X"}`, nil, "rpc-header-name"},
		{"mismatched multi-network maps are rejected", `{"db":"mainnet=/m.db,testnet=/t.db","rpc-url":"mainnet=https://m.example"}`, nil, "same networks"},
		{"a bad CORS origin list is rejected", `{"cors-allowed-origins":"https://a.example,,"}`, nil, "empty origin"},
		{"an origin with a path is rejected", `{"cors-allowed-origins":"https://a.example/x"}`, nil, "invalid CORS origin"},
		{"mainnet without an RPC URL is rejected", `{"network":"mainnet"}`, nil, "no RPC URL"},
		{"--network with a multi-network db is rejected", `{"network":"testnet","db":"mainnet=/m.db,testnet=/t.db","rpc-url":"mainnet=https://m.example,testnet=https://t.example"}`, nil, "cannot be combined"},
		{"an RPC map with a single database is rejected", `{"rpc-url":"mainnet=https://m.example,testnet=https://t.example"}`, nil, "multi-network serve"},
		{"a backwards sync range is rejected", `{"start-ledger":10,"stop-ledger":5}`, []string{"--for", "sync"}, "stop-ledger"},
		{"credentials in the RPC URL are rejected and not echoed", `{"rpc-url":"https://user:pw123@rpc.example"}`, nil, "credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(append([]string{}, tc.args...), writeCfg(t, tc.body))
			code, out, errOut := runCfg(t, args...)
			if code == exitOK || out != "" || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d out=%q err=%q, want failure containing %q", code, out, errOut, tc.want)
			}
			if strings.Contains(errOut, "pw123") {
				t.Fatalf("credentials leaked: %s", errOut)
			}
		})
	}
	t.Run("a missing file and a missing argument fail", func(t *testing.T) {
		if code, _, _ := runCfg(t, filepath.Join(t.TempDir(), "absent.json")); code == exitOK {
			t.Fatal("missing file passed")
		}
		if code, _, _ := runCfg(t); code == exitOK {
			t.Fatal("no file passed")
		}
	})
	t.Run("--json errors are JSON", func(t *testing.T) {
		code, _, errOut := runCfg(t, "--json", writeCfg(t, `{"nope":1}`))
		if code == exitOK || !strings.Contains(errOut, `"error"`) {
			t.Fatalf("exit %d %q", code, errOut)
		}
	})
	t.Run("checking opens no database", func(t *testing.T) {
		dir := t.TempDir()
		db := filepath.Join(dir, "never.db")
		// JSON-encode the path: a Windows temp path has backslashes.
		quoted, err := json.Marshal(db)
		if err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runCfg(t, writeCfg(t, `{"db":`+string(quoted)+`}`)); code != exitOK {
			t.Fatalf("%s", errOut)
		}
		if _, err := os.Stat(db); !os.IsNotExist(err) {
			t.Fatalf("database was created: %v", err)
		}
	})
}

func TestRedactURLs(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:p@h.example/x":                                 "https://[redacted]@h.example/x",
		"mainnet=https://a:b@m.example,testnet=https://t.example": "mainnet=https://[redacted]@m.example,testnet=https://t.example",
		"https://h.example/a@b":                                   "https://h.example/a@b",
	} {
		if got := redactURLs(in); got != want {
			t.Errorf("redactURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigRequiresSubcommand(t *testing.T) {
	var o, e bytes.Buffer
	if code := run([]string{"config"}, &o, &e); code == exitOK || !strings.Contains(e.String(), "config check") {
		t.Fatalf("exit %d %q", code, e.String())
	}
}

// TestConfigCheckAcceptsAndValidatesSQLitePragmas: serve and sync take the
// --sqlite-* flags (#394), so a file may set them, and config check rejects
// an out-of-range value as store.Open would.
func TestConfigCheckAcceptsAndValidatesSQLitePragmas(t *testing.T) {
	for _, target := range []string{"serve", "sync"} {
		t.Run(target+" reports the value", func(t *testing.T) {
			code, out, errOut := runCfg(t, "--for", target, writeCfg(t, `{"network":"testnet","db":"t.db","sqlite-cache-kib":4096}`))
			if code != exitOK || !strings.Contains(out, "sqlite-cache-kib") || !strings.Contains(out, "4096") {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
		t.Run(target+" rejects an out-of-range value", func(t *testing.T) {
			code, _, errOut := runCfg(t, "--for", target, writeCfg(t, `{"network":"testnet","db":"t.db","sqlite-cache-kib":-5}`))
			if code == exitOK || !strings.Contains(errOut, "pragma") {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
		})
	}
}
