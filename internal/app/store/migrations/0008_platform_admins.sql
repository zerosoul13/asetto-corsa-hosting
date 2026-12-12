-- Platform administrators, granted from the one-time bootstrap token or the
-- `appd admin` command. A user is a platform admin when a row exists here, or
-- while the deprecated -platform-admins-file still names their identity.
-- granted_by records how the grant happened: 'bootstrap' or 'cli'.
CREATE TABLE platform_admins (
    user_id    INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    granted_at INTEGER NOT NULL,
    granted_by TEXT    NOT NULL
);

-- At most one unused bootstrap token is live at a time. Only the SHA-256 of the
-- token is stored: a database leak yields no usable token. Times are Unix
-- seconds, like users and sessions.
CREATE TABLE bootstrap_tokens (
    token_hash BLOB    PRIMARY KEY,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER
);

CREATE INDEX bootstrap_tokens_expires_at ON bootstrap_tokens (expires_at);
