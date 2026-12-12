-- One-time invitations to join a team. Only the SHA-256 of the token is
-- stored, so a database leak does not yield a usable invite. Times are Unix
-- seconds.
CREATE TABLE team_invites (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id  INTEGER NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    created_by INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash BLOB    NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER
);

CREATE INDEX team_invites_tenant_id ON team_invites (tenant_id);

-- A tenant has exactly one owner. The transfer path demotes the old owner
-- before promoting the new one, so this invariant holds after every statement.
CREATE UNIQUE INDEX memberships_one_owner ON memberships (tenant_id)
    WHERE role = 'owner';
