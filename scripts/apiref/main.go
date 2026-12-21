// Command apiref regenerates the reference section of docs/api.md from
// docs/openapi.yaml, leaving the rest of the page as it is. Run it with
// make api-reference from the repository root; TestReferenceIsCurrent in
// internal/apiref fails CI when the committed page is stale.
package main

import (
	"fmt"
	"os"

	"github.com/Soroban-CII/soroindex/internal/apiref"
)

const (
	specPath = "docs/openapi.yaml"
	pagePath = "docs/api.md"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "apiref:", err)
		os.Exit(1)
	}
}

func run() error {
	spec, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	page, err := os.ReadFile(pagePath)
	if err != nil {
		return err
	}
	updated, err := apiref.Update(string(page), spec)
	if err != nil {
		return err
	}
	if updated == string(page) {
		return nil
	}
	return os.WriteFile(pagePath, []byte(updated), 0o644) // #nosec G306 G703 -- fixed repository path; a committed documentation page
}
