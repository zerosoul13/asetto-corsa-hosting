-- Built-in username and password accounts, for installs that run appd without
-- an OIDC provider. A local user is an ordinary users row with issuer
-- 'appd-local' and subject set to the lower-cased username, so tenants, teams,
-- sessions and platform admins work unchanged. Only the password lives here,
-- as a PHC argon2id string, so its parameters can change without a migration.
CREATE TABLE local_credentials (
    user_id       INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    username      TEXT    NOT NULL UNIQUE,
    password_hash TEXT    NOT NULL,
    updated_at    INTEGER NOT NULL
);
