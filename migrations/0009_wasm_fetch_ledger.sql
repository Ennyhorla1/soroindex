-- 0009_wasm_fetch_ledger: retain the ledger being indexed when a Wasm
-- fetch first failed, so stats can locate the oldest queued entry.

ALTER TABLE wasm_fetch_queue
  ADD COLUMN first_failed_ledger INTEGER
    CHECK (first_failed_ledger IS NULL OR first_failed_ledger BETWEEN 1 AND 4294967295);

CREATE INDEX idx_wasm_fetch_queue_first_failed_ledger
  ON wasm_fetch_queue (first_failed_ledger);
