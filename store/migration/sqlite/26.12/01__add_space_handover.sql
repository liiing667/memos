-- Space admin handover: a tracked, consent-based transfer of Space
-- administration from an outgoing administrator to an active member of the
-- same Space. At most one PENDING handover exists per Space; the generated
-- pending_slot marker is 1 only for PENDING rows and NULL otherwise, so the
-- unique index permits many terminal rows while serializing open requests.
CREATE TABLE IF NOT EXISTS space_handover (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT NOT NULL UNIQUE,
  space_id INTEGER NOT NULL,
  from_user_id INTEGER NOT NULL,
  to_user_id INTEGER NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('PENDING', 'ACCEPTED', 'REJECTED', 'CANCELLED')),
  created_ts BIGINT NOT NULL DEFAULT (strftime('%s', 'now')),
  resolved_ts BIGINT NOT NULL DEFAULT 0,
  pending_slot INTEGER GENERATED ALWAYS AS (CASE WHEN status = 'PENDING' THEN 1 ELSE NULL END) STORED
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_space_handover_pending ON space_handover(space_id, pending_slot);
CREATE INDEX IF NOT EXISTS idx_space_handover_to_user ON space_handover(to_user_id, status);
CREATE INDEX IF NOT EXISTS idx_space_handover_space ON space_handover(space_id, id DESC);
