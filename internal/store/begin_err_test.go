package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestBeginErrReportsTheCancellation: a BeginTx that fails because its
// context ended reports the context's error (SQLite itself only says
// "interrupted (9)"), and any other failure is passed through unchanged.
func TestBeginErrReportsTheCancellation(t *testing.T) {
	driver := errors.New("interrupted (9)")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := beginErr(ctx, driver)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "interrupted (9)") {
		t.Fatalf("ended context: err = %v, want context.Canceled with the driver's message", err)
	}
	err = beginErr(context.Background(), driver)
	if !errors.Is(err, driver) || errors.Is(err, context.Canceled) {
		t.Fatalf("live context: err = %v, want the driver's error", err)
	}
}
