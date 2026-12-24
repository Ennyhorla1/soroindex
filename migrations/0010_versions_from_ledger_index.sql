-- 0010_versions_from_ledger_index: the upgrade stream reads contract_versions
-- by range over from_ledger, ordered by (from_ledger, contract_id). The primary
-- key leads with contract_id, so without this index every replay walks all
-- contracts and sorts the result. See docs/query-plans.md.
CREATE INDEX idx_versions_from_ledger ON contract_versions (from_ledger, contract_id);
