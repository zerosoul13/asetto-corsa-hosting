CREATE TABLE hosting_requests (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id    INTEGER NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    requested_by INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    purpose      TEXT    NOT NULL CHECK (length(purpose) <= 500),
    region       TEXT    NOT NULL CHECK (region IN ('us-east', 'us-west', 'eu-west', 'eu-central', 'ap-southeast')),
    state        TEXT    NOT NULL CHECK (state IN ('pending', 'approved', 'denied')),
    decided_by   INTEGER REFERENCES users (id) ON DELETE SET NULL,
    decided_at   INTEGER,
    created_at   INTEGER NOT NULL
);

CREATE UNIQUE INDEX hosting_requests_one_pending_per_tenant
    ON hosting_requests (tenant_id)
    WHERE state = 'pending';

CREATE INDEX hosting_requests_tenant_id ON hosting_requests (tenant_id);
CREATE INDEX hosting_requests_state ON hosting_requests (state);
