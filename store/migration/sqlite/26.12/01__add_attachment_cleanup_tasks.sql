CREATE TABLE IF NOT EXISTS attachment_cleanup_task (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT NOT NULL UNIQUE,
  attachment_uid TEXT NOT NULL,
  attachment_id INTEGER NOT NULL DEFAULT 0,
  attachment_creator_id INTEGER NOT NULL DEFAULT 0,
  actor_user_id INTEGER NOT NULL DEFAULT 0,
  filename TEXT NOT NULL DEFAULT '',
  mime_type TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  storage_type TEXT NOT NULL DEFAULT '',
  reference TEXT NOT NULL DEFAULT '',
  object_key TEXT NOT NULL DEFAULT '',
  storage_id TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'PENDING',
  attempts INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_ts BIGINT NOT NULL DEFAULT (strftime('%s', 'now')),
  updated_ts BIGINT NOT NULL DEFAULT (strftime('%s', 'now')),
  finished_ts BIGINT
);

CREATE INDEX idx_attachment_cleanup_task_owner
  ON attachment_cleanup_task(attachment_creator_id, actor_user_id, created_ts DESC, id DESC);

CREATE INDEX idx_attachment_cleanup_task_status
  ON attachment_cleanup_task(status, updated_ts DESC, id DESC);

CREATE INDEX idx_attachment_cleanup_task_attachment_object
  ON attachment_cleanup_task(attachment_uid, object_key);
