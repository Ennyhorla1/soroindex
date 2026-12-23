package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/config"
)

// A provider on the wrong network is dropped and the next one serves the call.
func TestNewRPCFailsOverPastWrongNetwork(t *testing.T) {
	wrong := doctorRPC(t, "Public Global Stellar Network ; September 2015", 99)
	good := doctorRPC(t, config.Testnet.Passphrase, 42)
	cfg := config.Common{Network: config.Testnet, RPCURL: wrong.URL + "," + good.URL, RPCTimeout: 5e9, Concurrency: 1}
	c, err := newRPC(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	n, err := c.GetNetwork(context.Background())
	if err != nil || n.Passphrase != config.Testnet.Passphrase {
		t.Fatalf("network %q, %v", n.Passphrase, err)
	}
	tip, err := c.GetLatestLedger(context.Background())
	if err != nil || tip.Sequence != 42 {
		t.Fatalf("tip %d, %v: the wrong-network provider must never answer", tip.Sequence, err)
	}
}

// With every provider on the wrong network the call fails; it never serves
// the other network's data.
func TestNewRPCRefusesWhenEveryProviderIsOnTheWrongNetwork(t *testing.T) {
	a := doctorRPC(t, "Public Global Stellar Network ; September 2015", 1)
	b := doctorRPC(t, "Public Global Stellar Network ; September 2015", 2)
	cfg := config.Common{Network: config.Testnet, RPCURL: a.URL + "," + b.URL, RPCTimeout: 5e9, Concurrency: 1}
	c, err := newRPC(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetLatestLedger(context.Background()); err == nil {
		t.Fatal("expected an error when no provider serves the configured network")
	}
}

func TestDoctorReportsEachProvider(t *testing.T) {
	db, _, _ := readFixture(t)
	wrong := doctorRPC(t, "Public Global Stellar Network ; September 2015", 99)
	good := doctorRPC(t, config.Testnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", wrong.URL+","+good.URL)
	var out, errb bytes.Buffer
	run([]string{"doctor", "--json"}, &out, &errb)
	r := doctorReportOf(t, out.Bytes())
	if got := doctorCheckStatus(r, "rpc[1]"); got != doctorFail {
		t.Errorf("rpc[1] = %s, want fail (wrong network)", got)
	}
	if got := doctorCheckStatus(r, "rpc[2]"); got != doctorPass {
		t.Errorf("rpc[2] = %s, want pass", got)
	}
	if got := doctorCheckStatus(r, "rpc"); got != doctorPass {
		t.Errorf("rpc summary = %s, want pass: one provider works", got)
	}
	if got := doctorCheckStatus(r, "lag"); got != doctorPass {
		t.Errorf("lag = %s, want pass: it reads the first healthy provider", got)
	}
}

func TestDoctorFailsWhenNoProviderWorks(t *testing.T) {
	db, _, _ := readFixture(t)
	a := doctorRPC(t, "Public Global Stellar Network ; September 2015", 1)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", a.URL+",http://127.0.0.1:1")
	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code == exitOK {
		t.Fatal("doctor passed with no usable provider")
	}
	if got := doctorCheckStatus(doctorReportOf(t, out.Bytes()), "rpc"); got != doctorFail {
		t.Fatalf("rpc summary = %s, want fail", got)
	}
}
