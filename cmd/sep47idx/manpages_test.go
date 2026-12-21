package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryCommandHasManPage(t *testing.T) {
	for name, cmd := range commands {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "man", "sep47idx-"+name+".1")
			page, err := os.ReadFile(path) // #nosec G304 -- names come only from the static command registry
			if err != nil {
				t.Fatalf("read generated man page: %v", err)
			}
			content := string(page)
			if !strings.Contains(content, `.TH "SEP47IDX-`+name+`" "1"`) ||
				!strings.Contains(content, `sep47idx-`+name+` \- `+cmd.summary) ||
				!strings.Contains(content, "Usage of "+name+":") {
				t.Fatalf("man page is missing command metadata or flag help: %s", path)
			}
		})
	}
}
