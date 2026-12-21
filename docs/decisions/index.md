# Design decision records

These records explain the choices that shape the index. They link to the
implementation, tests and primary specifications that support each decision.

| Decision | Record |
| --- | --- |
| Keep declared, inferred, verified and protocol evidence separate | [Trust tiers](trust-tiers.md) |
| Normalize SEP-47 declarations leniently and retain anomalies | [SEP-47 parsing](sep47-parsing.md) |
| Match interface functions by ordered types, not parameter names | [Interface matching](interface-matching.md) |
| Keep one SQLite database file per network | [SQLite per network](sqlite-per-network.md) |
| Parse Wasm without executing it | [No Wasm execution](no-wasm-execution.md) |
| Resolve CAP-85 references and version every affected contract | [CAP-85 references](cap-85-references.md) |
