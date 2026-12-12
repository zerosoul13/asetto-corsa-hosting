# Web User Interface Design

## Summary

The web interface is divided into two surfaces:

1. **Admin operations UI**: Platform-team users manage hosts and Assetto Corsa instances.
2. **Tenant dashboard**: Users view instance and session statistics without lifecycle or infrastructure controls.

Only team/admin accounts receive instance management. The tenant dashboard is read-only.

Superseded in part: tenant owners and team admins now operate their own server (see [the Linux VM platform design](linux-vm-platform-design.md), Reversed decisions).

## Application Shell

Use a persistent application shell with:

- Overview
- Instances
- Hosts
- Settings
- Tenant/workspace status
- Account status

The implementation may use server-rendered Go HTML rather than a separate React application. Decision: #58.

## Admin Surface

The admin screen is local-only by default. The operator may explicitly opt in with `hostd -allow-tailnet` and a Tailscale `-listen` address to reach it over their tailnet; over Tailscale it then requires a password (`-admin-password-file`, HTTP Basic carried inside WireGuard), and hostd refuses to start on a non-loopback address without one. Loopback connections need no login. Public and LAN addresses stay refused.

The admin surface owns:

- Start
- Stop
- Retry
- Host setup
- Host diagnostics
- Reachability checks
- Lifecycle audit records

Lifecycle actions must:

- Be disabled while a command is pending.
- Prevent duplicate submissions.
- Show inline success or failure feedback.
- Be enforced by backend role checks.

## Tenant Dashboard

The tenant dashboard may show:

- Server availability.
- Connected-player aggregate count.
- Active session state.
- Session duration.
- Recent session events.
- Last completed session summary.
- Last successful data-update time.

The tenant dashboard must not show:

- Start, Stop, Retry, or host controls.
- Host names or public addresses.
- Credentials or host diagnostics.
- Infrastructure configuration.
- Other tenants' data.

## Instance Status

Represent process and network state separately.

### Lifecycle states

- Unknown
- Starting
- Running
- Stopping
- Failed

Lifecycle status must include:

- Last observed time.
- Cause of the latest transition.
- Exit details when Failed.
- An explicit Retry action for failure recovery.

### Reachability states

- Unknown
- Reachable
- Unreachable
- Tailscale unavailable
- Public fallback required

Reachability must never be inferred from process state alone.

## Refresh Behavior

- Automatic dashboard refresh is permitted only at intervals of 60 seconds or longer.
- No automatic refresh interval may be shorter than 60 seconds.
- Provide a manual refresh action.
- Prefer server polling to WebSockets for the initial implementation.
- Use short polling only for operations that require tighter feedback; the tenant dashboard remains at the minimum 60-second cadence.

## Layout

### Admin lifecycle screen

Use:

- A primary instance card.
- A compact process-status details panel.
- A separate reachability and diagnostics section.
- A lifecycle audit/history section.

### Tenant dashboard

Use:

- A compact availability summary.
- Active-session details.
- Aggregate player count.
- Recent session activity.
- Last completed-session summary.
- Clear stale or unavailable-data states.

## Failure and Empty States

- Unexpected process exit shows an inline Failed banner with exit details and Retry.
- A missing or stale metric shows Unknown, not zero.
- Zero is displayed only when the platform has confirmed the value is zero.
- Every stale value shows its last successful update time.
- With no active session, show “No active session.”
- A no-host dashboard shows the setup checklist rather than an empty instance grid.

## Data and Privacy

- Lap, telemetry, and AI-review features require implementation of a consented, versioned performance-data format (#84, #86).
- Tenant performance data remains user/export-controlled.
- Tenant dashboards show aggregate player counts rather than player identities by default.
- Admin access to identity or moderation data requires a justified support, audit, or moderation need.

## Visual Direction

Use a restrained operations-console style:

- Neutral dark surfaces.
- Compact cards and tables.
- Clear status colors.
- Text and icons in addition to color.
- Minimal decorative graphics.
- Visible keyboard focus.
- Semantic status labels.
- WCAG AA contrast targets.

## Accessibility

The interface must support:

- Keyboard navigation.
- Visible focus indicators.
- Screen-reader status text.
- Non-color-only status indicators.
- Accessible inline error and success feedback.

## Tests

UI work must prove:

- Only admin roles can render lifecycle controls.
- Lifecycle actions are denied by the backend for tenant users.
- Pending actions disable duplicate submissions.
- Running requires observed process state, not requested state.
- Failed shows exit details and Retry.
- Reachability differs from process state.
- Tenant data is scoped by tenant ownership.
- Stale data renders Unknown and its last successful update time.
- Automatic refresh never runs more frequently than once per 60 seconds.
