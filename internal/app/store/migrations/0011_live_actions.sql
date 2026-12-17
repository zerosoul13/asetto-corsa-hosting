-- Every live admin command the portal sent to a running server (issue #172):
-- who, which server, the command and its arguments (broadcast text included),
-- when, how it ended and the result the person was shown. No secret is ever
-- stored: the RCON password never leaves the host. Rows are append-only: the
-- trigger refuses any update; the store keeps the newest 200 per server and
-- deletes older ones. actor_name keeps who it was after the user is deleted.
-- Times are Unix seconds. Deleting the server or the tenant deletes its rows.
CREATE TABLE live_actions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    agent_id   TEXT    NOT NULL REFERENCES agents (id)  ON DELETE CASCADE,
    tenant_id  INTEGER NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    actor_id   INTEGER REFERENCES users (id) ON DELETE SET NULL,
    actor_name TEXT    NOT NULL,
    action     TEXT    NOT NULL CHECK (action IN ('settime', 'setweather', 'say')),
    args       TEXT    NOT NULL,
    -- confirmed: the server's own success reply. answered: the server replied
    -- without confirming it. refused: not sent, refused, or an error reply.
    outcome    TEXT    NOT NULL CHECK (outcome IN ('confirmed', 'answered', 'refused')),
    result     TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE INDEX live_actions_agent ON live_actions (agent_id, id);

-- The only update allowed is the one ON DELETE SET NULL makes to actor_id.
CREATE TRIGGER live_actions_append_only BEFORE UPDATE ON live_actions
WHEN NEW.id IS NOT OLD.id OR NEW.agent_id IS NOT OLD.agent_id OR NEW.tenant_id IS NOT OLD.tenant_id
  OR NEW.actor_name IS NOT OLD.actor_name OR NEW.action IS NOT OLD.action OR NEW.args IS NOT OLD.args
  OR NEW.outcome IS NOT OLD.outcome OR NEW.result IS NOT OLD.result OR NEW.created_at IS NOT OLD.created_at
  OR NEW.actor_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'live_actions is append-only');
END;
