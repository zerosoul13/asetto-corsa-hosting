-- Every match config the portal applied to an enrolled server: who, when, the
-- config version before and after, and how it ended. match_json is an
-- explicit allowlist of Match fields (see storedMatch), never a password. A version with a
-- preset name is kept for good; unnamed ones are pruned to a fixed count per
-- server. Times are Unix seconds. Deleting the server or the tenant deletes its
-- versions; deleting the user keeps the row and clears who.
CREATE TABLE config_versions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    agent_id    TEXT    NOT NULL REFERENCES agents (id)  ON DELETE CASCADE,
    tenant_id   INTEGER NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    match_json  TEXT    NOT NULL,
    created_by  INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at  INTEGER NOT NULL,
    old_version TEXT    NOT NULL,
    new_version TEXT    NOT NULL DEFAULT '',
    -- pending: sent to the host, which has not yet said how it ended.
    outcome     TEXT    NOT NULL CHECK (outcome IN ('pending', 'applied', 'restart_failed', 'rejected', 'no_change')),
    preset      TEXT,
    -- preset_key is the preset name lower-cased, so names that differ only in
    -- case are the same name.
    preset_key  TEXT
);

CREATE INDEX config_versions_agent ON config_versions (agent_id, id);
CREATE UNIQUE INDEX config_versions_preset ON config_versions (agent_id, preset_key) WHERE preset_key IS NOT NULL;
