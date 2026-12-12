-- Enrolled servers: an agent minted through the API is bound to the tenant that
-- asked for it. CLI-minted agents keep tenant_id NULL. Deleting a tenant
-- unbinds its agents rather than deleting them, so the credential row keeps its
-- history and can still be revoked.
ALTER TABLE agents ADD COLUMN tenant_id INTEGER REFERENCES tenants (id) ON DELETE SET NULL;

CREATE INDEX agents_tenant_id ON agents (tenant_id);
