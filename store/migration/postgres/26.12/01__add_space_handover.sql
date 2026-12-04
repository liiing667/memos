-- Space admin handover: a tracked, consent-based transfer of Space
-- administration from an outgoing administrator to an active member of the
-- same Space. The generated pending_slot marker is 1 only for PENDING rows
-- and NULL otherwise; Postgres unique indexes treat NULLs as distinct, so the
-- composite unique index enforces at most one open handover per Space while
-- retaining every terminal record.
CREATE TABLE IF NOT EXISTS space_handover (
  id SERIAL PRIMARY KEY,
  uid TEXT NOT NULL UNIQUE,
  space_id INTEGER NOT NULL,
  from_user_id INTEGER NOT NULL,
  to_user_id INTEGER NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('PENDING', 'ACCEPTED', 'REJECTED', 'CANCELLED')),
  created_ts BIGINT NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  resolved_ts BIGINT NOT NULL DEFAULT 0,
  pending_slot INTEGER GENERATED ALWAYS AS (CASE WHEN status = 'PENDING' THEN 1 ELSE NULL END) STORED
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_space_handover_pending ON space_handover(space_id, pending_slot);
CREATE INDEX IF NOT EXISTS idx_space_handover_to_user ON space_handover(to_user_id, status);
CREATE INDEX IF NOT EXISTS idx_space_handover_space ON space_handover(space_id, id DESC);
