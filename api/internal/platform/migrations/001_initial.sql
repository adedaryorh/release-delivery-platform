-- Single-workspace transactional prototype. See architecture.md for scaling limits.
CREATE TABLE IF NOT EXISTS platform_state (
 id integer PRIMARY KEY CHECK (id = 1), document jsonb NOT NULL
);
CREATE TABLE IF NOT EXISTS audit_events (
 id bigserial PRIMARY KEY, created_at timestamptz NOT NULL,
 actor text NOT NULL, action text NOT NULL, target text NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_events_target_idx ON audit_events(target, id DESC);
