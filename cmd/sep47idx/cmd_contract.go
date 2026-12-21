package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

func init() {
	commands["contract"] = command{summary: "show a contract's claims and optional full history", run: runContract}
}

func runContract(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("contract", stderr, jsonMode)
	resolve := config.RegisterCommon(fs)
	history := fs.Bool("history", false, "include claims for every code version")
	id, err := parseObject(fs, args)
	if err != nil {
		return readExit("contract", err, stderr, jsonMode)
	}
	cfg, err := resolve()
	if err != nil {
		return readExit("contract", err, stderr, jsonMode)
	}
	if err = store.ValidateContractID(id); err != nil {
		return readExit("contract", err, stderr, jsonMode)
	}
	err = readIndex(cfg, func(ctx context.Context, s *store.Store, rulesets map[int]string) error {
		if *history {
			d, err := s.History(ctx, id, cfg.Network.Name, rulesets)
			if err != nil {
				return err
			}
			if cfg.JSON {
				return jsonOutput(stdout, d)
			}
			if _, err = fmt.Fprintf(stdout, "%s (%s), as of ledger %d\n", id, d.Network, d.AsOfLedger); err != nil {
				return err
			}
			for _, v := range d.History {
				hash := "no Wasm"
				if v.WasmHash != nil {
					hash = *v.WasmHash
				}
				to := "current"
				if v.ToLedger != nil {
					to = fmt.Sprint(*v.ToLedger)
				}
				if _, err = fmt.Fprintf(stdout, "%d..%s  %s\n", v.FromLedger, to, hash); err != nil {
					return err
				}
				if v.Changes != nil {
					if err = printChanges(stdout, v.Changes); err != nil {
						return err
					}
				}
				if err = printClaims(stdout, v.Claims); err != nil {
					return err
				}
			}
			return nil
		}
		d, err := s.Contract(ctx, id, cfg.Network.Name, rulesets)
		if err != nil {
			return err
		}
		versions, err := ruleVersions()
		if err != nil {
			return err
		}
		if err := s.AnnotateContract(ctx, &d, versions.Highest); err != nil {
			return err
		}
		out, err := newContractOutput(ctx, s, d)
		if err != nil {
			return err
		}
		if cfg.JSON {
			return jsonOutput(stdout, out)
		}
		hash := "no Wasm"
		if d.WasmHash != nil {
			hash = *d.WasmHash
		}
		if _, err = fmt.Fprintf(stdout, "%s (%s, %s), archived=%t, as of ledger %d\nWasm: %s\n", id, d.Network, d.Kind, d.Archived, d.AsOfLedger, hash); err != nil {
			return err
		}
		if d.ExecRef != nil {
			if _, err = fmt.Fprintf(stdout, "Executable reference: %s / %s\n", d.ExecRef.Owner, d.ExecRef.Tag); err != nil {
				return err
			}
		}
		if err = printLifetime(stdout, out); err != nil {
			return err
		}
		return printClaims(stdout, d.Claims)
	})
	return readExit("contract", err, stderr, jsonMode)
}

// contractOutput is the contract detail plus the archival TTL and the
// provenance of the current version. Unknown values are JSON null, never a
// zero: live_until_ledger is null until a TTL has been observed, and the
// provenance fields are null for seeded rows and ledger-upgrade entries.
type contractOutput struct {
	store.ContractDetail
	LiveUntilLedger      *uint32 `json:"live_until_ledger"`
	CreatedTxHash        *string `json:"created_tx_hash"`
	CreatedSourceAccount *string `json:"created_source_account"`
}

func newContractOutput(ctx context.Context, s *store.Store, d store.ContractDetail) (contractOutput, error) {
	out := contractOutput{ContractDetail: d}
	var err error
	if out.LiveUntilLedger, err = s.LiveUntil(ctx, d.ContractID); err != nil {
		return out, err
	}
	for i := len(d.History) - 1; i >= 0; i-- {
		if d.History[i].ToLedger == nil {
			out.CreatedTxHash = d.History[i].CreatedTxHash
			out.CreatedSourceAccount = d.History[i].CreatedSourceAccount
			break
		}
	}
	return out, nil
}

// printLifetime prints the TTL and provenance, saying "unknown" rather than
// leaving a line out when the index never recorded the value.
func printLifetime(out io.Writer, c contractOutput) error {
	ttl, tx, src := "unknown (TTL not observed)", "unknown", "unknown"
	if c.LiveUntilLedger != nil {
		ttl = fmt.Sprint(*c.LiveUntilLedger)
	}
	if c.CreatedTxHash != nil {
		tx = *c.CreatedTxHash
	}
	if c.CreatedSourceAccount != nil {
		src = *c.CreatedSourceAccount
	}
	_, err := fmt.Fprintf(out, "Live until ledger: %s\nCreated by transaction: %s\nCreated by source account: %s\n", ttl, tx, src)
	return err
}

func printClaims(out io.Writer, claims []store.ClaimDetail) error {
	if len(claims) == 0 {
		_, err := fmt.Fprintln(out, "No stored SEP evidence.")
		return err
	}
	for _, c := range claims {
		inferred, verified := "not run", "not run"
		if c.Inferred != nil {
			inferred = c.Inferred.Status + " (" + c.Inferred.RulesetVersion + ")"
			if c.Inferred.MatchedVersion != nil {
				inferred += ", implements " + *c.Inferred.MatchedVersion
			}
		}
		if c.Verified != nil {
			verified = fmt.Sprintf("%s (%s %s; stale=%t)", c.Verified.Verdict, c.Verified.Tool, c.Verified.ToolVersion, c.Verified.Stale)
		}
		if _, err := fmt.Fprintf(out, "SEP-%d: declared=%t, inferred=%s, verified=%s, protocol=%t\n", c.SEP, c.Declared, inferred, verified, c.Protocol); err != nil {
			return err
		}
		if c.Inferred != nil {
			switch c.Inferred.Status {
			case "no_spec":
				if _, err := fmt.Fprintln(out, "  (no spec section — interface cannot be compared)"); err != nil {
					return err
				}
			default:
				m := store.WasmMatch{SEP: c.SEP, Missing: c.Inferred.Missing, Mismatched: c.Inferred.Mismatched}
				if err := writeMatchEvidence(out, m); err != nil {
					return err
				}
			}
		}
		if c.Verified != nil {
			if _, err := fmt.Fprintln(out, "A pass means the suite's checks passed; it is not a security audit."); err != nil {
				return err
			}
		}
	}
	return nil
}

func printChanges(out io.Writer, changes *store.Changes) error {
	if changes == nil {
		return nil
	}
	if changes.Declared != nil {
		tc := changes.Declared
		if _, err := fmt.Fprintf(out, "  declared: gained=%v lost=%v\n", intList(tc.Gained), intList(tc.Lost)); err != nil {
			return err
		}
	}
	if changes.Inferred != nil {
		tc := changes.Inferred
		if _, err := fmt.Fprintf(out, "  inferred: gained=%v lost=%v\n", intList(tc.Gained), intList(tc.Lost)); err != nil {
			return err
		}
	}
	if changes.Protocol != nil {
		tc := changes.Protocol
		if _, err := fmt.Fprintf(out, "  protocol: gained=%v lost=%v\n", intList(tc.Gained), intList(tc.Lost)); err != nil {
			return err
		}
	}
	return nil
}

func intList(xs []int) string {
	if len(xs) == 0 {
		return "-"
	}
	b := strings.Builder{}
	for i, x := range xs {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "SEP-%d", x)
	}
	return b.String()
}
