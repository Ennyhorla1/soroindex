# Glossary

Terms used throughout the soroindex documentation. Each term links to the page
where it is covered in depth.

---

**archived**
A contract or Wasm entry whose on-chain persistent storage has expired and been
evicted by the Stellar archival process. The index keeps the last known data
for every archived entry and sets `archived: true` on the response; it never
silently drops an archived entry. See [How it works](how-it-works.md).

---

**declared**
A [trust tier](trust-tiers.md). A contract is _declared_ for SEP _N_ when its
`contractmetav0` section contains a `sep` entry listing _N_. The index records
exactly what the contract says, without evaluating whether the claim is
accurate.

---

**executable reference**
A CAP-85 contract executable type (`CONTRACT_EXECUTABLE_EXTERNAL_REF`) in
which the contract's code is not stored in the contract's own instance entry
but in a persistent `CONTRACT_DATA` entry owned by another contract and keyed
by an opaque tag. Updating that one entry upgrades every contract that
references it, with no change to their own instance entries. The index tracks
these contracts under `kind: wasm_ref`. See [Architecture](architecture.md).

---

**inferred**
A [trust tier](trust-tiers.md). A contract is _inferred_ for SEP _N_ when its
`contractspecv0` section matches the rule file for SEP _N_ — that is, every
required function is present with the right parameter types — regardless of
whether the contract declares SEP _N_ in its meta. A contract that is inferred
but not declared is the **undeclared gap**.

---

**parser version**
The value of the `sepmeta.ParserVersion` constant at the time a Wasm entry was
analysed. It appears in every API response that carries derived data so that
consumers can tell which version of the parsing logic produced a given result.
See [How it works](how-it-works.md).

---

**protocol**
A [trust tier](trust-tiers.md). A Stellar Asset Contract (SAC) implements
SEP-41 by protocol definition, regardless of what its meta says. It is never
labelled `declared` or `inferred`. See [Trust tiers](trust-tiers.md).

---

**retention window**
The range of ledgers kept by the Stellar RPC endpoint, expressed as
`[oldestLedger, latestLedger]`. The sync loop exits with `ErrRetentionGap`
when the next ledger to process has already fallen outside this window, because
ledgers cannot be skipped. See [How it works](how-it-works.md).

---

**ruleset version**
The `ruleset_version` field inside a rule file (for example
`"sep41-v0.5.2"`). It identifies which version of the SEP's interface
definition the inferred-tier match was computed against. It is recorded in the
`interface_matches` table and returned in every inferred-tier API response so
that a recompute triggered by a rule-file update can be distinguished from the
original result. See [Rule files](rule-files.md).

---

**undeclared gap**
A contract whose `contractspecv0` section matches a SEP's rule file
(`inferred` status `match`) but whose `contractmetav0` section does not list
that SEP at all. It is an `inferred` contract, not a `declared` one. The gap
command (`sep47idx gap`) lists them. See [Trust tiers](trust-tiers.md).

---

**verified**
A [trust tier](trust-tiers.md). A contract is _verified_ for SEP _N_ when it
is `declared` for that SEP **and** soroban-guard exited 0 on the exact Wasm
hash currently deployed. Verification is tied to a Wasm hash: after any
upgrade the previous verification is marked `stale: true` and not counted.
Verification is available on testnet only. See [Trust tiers](trust-tiers.md).

---

**Wasm hash**
The SHA-256 hash, encoded as 64 lowercase hexadecimal characters, of the
compiled WebAssembly bytecode stored in a `CONTRACT_CODE` ledger entry. It is
the primary key of the `wasm` table and the stable identifier for a particular
version of a contract's code. See [How it works](how-it-works.md).
