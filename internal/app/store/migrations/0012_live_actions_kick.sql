-- Kick joins the live actions (issue #173). SQLite cannot change a CHECK
-- constraint in place, so the table is rebuilt with the same columns, rows,
-- index and append-only trigger, and an action list that adds 'kick'. Its
-- args name the player and the car slot, never a Steam ID. There is no ban:
-- AssettoServer 0.0.54's ban is permanent and has no unban.
CREATE TABLE live_actions_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    agent_id   TEXT    NOT NULL REFERENCES agents (id)  ON DELETE CASCADE,
    tenant_id  INTEGER NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    actor_id   INTEGER REFERENCES users (id) ON DELETE SET NULL,
    actor_name TEXT    NOT NULL,
    action     TEXT    NOT NULL CHECK (action IN ('settime', 'setweather', 'say', 'kick')),
    args       TEXT    NOT NULL,
    -- confirmed: the server's own success reply. answered: the server replied
    -- without confirming it. refused: not sent, refused, or an error reply.
    outcome    TEXT    NOT NULL CHECK (outcome IN ('confirmed', 'answered', 'refused')),
    result     TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);

INSERT INTO live_actions_new (id, agent_id, tenant_id, actor_id, actor_name, action, args, outcome, result, created_at)
SELECT id, agent_id, tenant_id, actor_id, actor_name, action, args, outcome, result, created_at FROM live_actions;

DROP TABLE live_actions;
ALTER TABLE live_actions_new RENAME TO live_actions;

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
