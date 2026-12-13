# User Onboarding Design

> **Status (2026-12-12).** Still holds: account and tenant first, host setup afterwards and resumable; server-side authorization; cross-tenant denial. Reversed or paused (issue #132): sign-in is no longer OIDC-only (built-in local accounts, PR #138), the hosting-approval entry model is paused behind `-hosting-requests` (issue #133, PR #139), and host enrollment is pairing by code (PR #136, PR #137, PR #145). See [the Linux VM platform design](linux-vm-platform-design.md#reversed-decisions) for the north star and the full list.

## Summary

Onboarding creates an individual account and personal tenant first, while hosting access is provisioned separately by the platform team. Users are not granted infrastructure administration or instance control simply by creating an account.

## Entry Model

- Users may self-register.
- Account creation creates a personal tenant workspace immediately.
- Hosting access may require operator approval because it has cost and abuse implications. **Paused (2026-12-12):** the approval step is off by default (`-hosting-requests`, issue #133, PR #139) because tenants bring their own server. The table and code stay for if provisioning returns.
- Additional workspace users can be invited later.
- Host enrollment occurs after account and tenant creation.

## Identity

- Built-in local accounts are the default sign-in: `appd -local-accounts`, passwords hashed with argon2id (PR #138). This replaces the earlier "no email/password" stance, because a self-hosted community should not need an external identity provider.
- OIDC is optional. When configured, use one provider and one established OIDC library.
- The first platform admin is created with a one-time bootstrap token (PR #135). More admins come from `appd admin grant`. `-platform-admins-file` is deprecated.
- Map the verified identity to tenant ownership on the server.
- The provider is Autentico, self-hosted (#44). `appd` uses standard OIDC only (discovery, JWKS, standard claims), so changing provider means changing the issuer and client configuration, not code.

## Onboarding Flow

1. A user registers or signs in.
2. The platform verifies the identity and creates or resolves the tenant.
3. The user sees a personal tenant dashboard.
4. If no host is enrolled, the dashboard shows an enrollment/setup checklist.
5. The user follows a separate host-enrollment flow.
6. Account and tenant setup remain complete even when host setup is unfinished.

## Host Enrollment

Host enrollment is separate from account onboarding. A server joins by pairing code (issue #132):

1. The owner installs `hostd` on their own PC, spare PC or remote server, with Tailscale installed and configured (PR #147).
2. `hostd` dials out to `appd` and prints a pairing code (PR #137).
3. The owner claims the code in the portal under Servers → Add server, which attaches the server to their tenant (PR #136, PR #145).
4. `hostd` reports host information and `appd` shows it in the portal.

Copying an enrollment credential by hand remains possible for automation. The agent channel accepts appd-held TLS, a trusted TLS proxy (`-trusted-proxy`) or plain http between tailnet addresses (PR #134).

Enrollment must still verify:

- Host executable path and working directory.
- Host connectivity.
- Tailscale status where private game traffic is used.
- Firewall and reachability results.
- Whether the host reports Ready.

## Authorization

- Tenant users receive no instance lifecycle controls.
- Only authenticated platform team/admin accounts may operate instances or hosts.

Superseded in part: tenant owners and team admins now operate their own server (see [the Linux VM platform design](linux-vm-platform-design.md), Reversed decisions).

- Authorization is enforced server-side for every action.
- UI restrictions are not a substitute for backend role checks.
- Tenant data access is scoped to the authenticated tenant.

## Acceptance Criteria

- A new user can complete account and tenant creation without having a host.
- A completed account can return later to enroll a host.
- Tenant users cannot access lifecycle, host setup, credentials, or host diagnostics.
- Admin approval is required before hosting access is activated. (Paused while `-hosting-requests` is off; issue #133.)
- Cross-tenant access is denied and tested.
