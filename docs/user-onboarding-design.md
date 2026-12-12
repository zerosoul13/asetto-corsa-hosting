# User Onboarding Design

## Summary

Onboarding creates an individual account and personal tenant first, while hosting access is provisioned separately by the platform team. Users are not granted infrastructure administration or instance control simply by creating an account.

## Entry Model

- Users may self-register.
- Account creation creates a personal tenant workspace immediately.
- Hosting access may require operator approval because it has cost and abuse implications.
- Additional workspace users can be invited later.
- Host enrollment occurs after account and tenant creation.

## Identity

- Use an external OpenID Connect provider for passwordless social/email sign-in.
- Use one provider and one established OIDC library initially.
- Keep custom email/password credential handling out of the platform.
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

Host enrollment is separate from account onboarding and must verify:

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
- Admin approval is required before hosting access is activated.
- Cross-tenant access is denied and tested.
