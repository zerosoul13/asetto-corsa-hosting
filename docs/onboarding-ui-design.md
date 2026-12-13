# Onboarding UI Design

> **Status (2026-12-12).** Still holds: single sign-in screen, dashboard with checklist, safe inline errors, server-side resume, separate setup and read-only sections, the visual system. Paused or superseded (issue #132): the hosting-access card, approval-state refresh, approval request form and the staged enrollment wizard are replaced by the Servers → Add server screen, where an owner claims the code printed by `hostd` (PR #145). The approval flow is paused behind `-hosting-requests` (issue #133, PR #139). Sign-in also offers built-in local accounts (PR #138).

This design defines the interface and interaction boundaries for account onboarding, personal tenant creation, hosting-access approval, and resumable host enrollment. It is a tenant-safe setup experience; it does not grant infrastructure or instance lifecycle permissions.

Superseded in part: tenant owners and team admins now operate their own server (see [the Linux VM platform design](linux-vm-platform-design.md), Reversed decisions).

## Terms

- **Personal tenant**: The user's private workspace, created from their verified identity and independently usable without a host. Avoid: account, workspace.
- **Hosting access**: Operator-approved permission to proceed with host enrollment and, for platform team members, infrastructure operations. Avoid: instance access, admin access.
- **Host enrollment**: The separate technical setup that verifies a host and makes it eligible for Assetto Corsa lifecycle management. Avoid: account setup, registration.
- **Approval state**: The server-confirmed status of a user's request for hosting access, independent of account and tenant completion. Avoid: account status, host status.
- **Enrollment state**: A stage of host setup that records whether executable, connectivity, firewall, reachability, and Ready checks have succeeded. Avoid: approval state, lifecycle state.

## Why

Users need to enter through a simple OIDC sign-in, create a personal tenant, continue or return later when no host is available, and request hosting access without confusing approval with permission or presenting infrastructure controls to ordinary tenants.

## Locked decisions

### Entry surface

One sign-in screen with provider buttons and an explanation that sign-in creates or resumes an account.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| One sign-in screen | good | good | good | good | **Selected** |
| Separate register/sign-in pages | mixed | mixed | good | good | Rejected |
| Multi-step wizard before OIDC | poor | mixed | poor | mixed | Rejected |

Separate registration and sign-in pages add duplication. A pre-provider wizard adds friction and delays the external identity handoff.

### Post-sign-in destination

A completed personal tenant returns the user to a dashboard containing a visible host-enrollment checklist and read-only tenant status.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Dashboard with checklist and read-only status | good | good | good | good | **Selected** |
| Focused welcome flow | mixed | good | mixed | good | Rejected |
| Dismissible modal checklist | poor | mixed | poor | good | Rejected |

The focused flow is less durable as a destination, while a dismissible modal can hide incomplete setup indefinitely.

### Hosting access presentation

> **Paused (2026-12-12)**: shown only when `-hosting-requests` is on (issue #133, PR #139).

Before approval, show a hosting-access card in a server-confirmed state with an explicit approval-request action. Do not expose host setup or lifecycle controls.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Hosting access required card with request action | good | good | good | good | **Selected** |
| Hide hosting setup until approved | mixed | good | good | good | Rejected |
| Allow setup before approval | poor | poor | poor | mixed | Rejected |

Hiding the option is less informative, and starting setup before approval creates a false lifecycle state and unnecessary infrastructure work.

### Approval-state refresh

> **Paused (2026-12-12)**: applies only when `-hosting-requests` is on (issue #133, PR #139).

Use one server-confirmed state on each visit and a manual refresh action. Do not run automatic approval polling more frequently than the platform's dashboard minimum.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Visit/manual-refresh state | good | good | good | good | **Selected** |
| Notification on approval | mixed | good | mixed | mixed | Rejected |
| 60-second automatic refresh | mixed | mixed | good | mixed | Rejected |

Notifications remain future infrastructure, and short dashboard polling adds cost without a safety benefit.

### Approval request form

> **Paused and superseded (2026-12-12)**: there is no request form by default. Owners go straight to Servers → Add server (PR #145, issue #132).

Collect a short team purpose, desired region, and the verified OIDC identity and tenant context. Do not collect legal identity, address, phone number, or payment details before they are needed.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Purpose and region plus verified context | good | good | good | good | **Selected** |
| Full legal and payment profile | poor | mixed | poor | poor | Rejected |
| Free text without account context | mixed | poor | poor | good | Rejected |

Purpose and region give operators enough context, while verified identity and tenant ownership preserve accountability.

### Host enrollment

> **Superseded (2026-12-12)**: the staged wizard is replaced by the Add server screen, where the owner enters the pairing code from `hostd` (PR #145). The retained per-step results below are the original plan.

Approved users enter a staged enrollment wizard that retains the result of each prerequisite before continuing.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Staged wizard with retained results | good | good | good | mixed | **Selected** |
| Single form and final check | mixed | mixed | poor | good | Rejected |
| External documentation handoff | poor | mixed | poor | good | Rejected |

Its weakest axis is cost because staged state and UI require implementation, but it is safer and more resumable than a one-shot check.

### Enrollment failures

Present inline step errors with safe fix hints, Retry, and an operator-support handoff. Do not reveal raw command output, credentials, or internal host addresses to tenants.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Safe inline errors and support handoff | good | good | good | good | **Selected** |
| Generic failed badge | mixed | mixed | mixed | good | Rejected |
| Raw output and internal addresses | poor | poor | poor | good | Rejected |

### OIDC return and setup recovery

Return through a server-resolved destination that identifies the last completed stage and presents the next safe action. Do not restart discovery on every sign-in.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Server-resolved resume destination | good | good | good | good | **Selected** |
| Always return to overview | good | mixed | good | good | Rejected |
| Restart the wizard | poor | poor | poor | mixed | Rejected |

### Tenant setup and session layout

Separate setup cards from read-only availability and session cards under explicit section headings. Setup actions must not resemble instance lifecycle controls.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Separate setup and read-only sections | good | good | good | good | **Selected** |
| One mixed task list | mixed | mixed | mixed | good | Rejected |
| Single status hero card | poor | poor | poor | good | Rejected |

## Routine choices

- The no-host dashboard checklist includes: request hosting access, verify identity and tenant completion, and enroll a host. Tenant diagnostics remain outside the checklist.
- The approval card distinguishes: not requested, pending, approved, denied, and withdrawn or expired.
- Pending approval shows submitted time and can include cancel-request behavior.
- Approved access shows a host-enrollment action.
- Denied access shows a safe reason and resubmit or support guidance.
- Withdrawn or expired access shows restart guidance.
- Host-enrollment verification covers executable path, working directory, connectivity, Tailscale status, firewall and reachability, and Ready status.
- Account and tenant setup remain complete even when host setup is unfinished.
- Tenant users receive no instance lifecycle controls, credentials, host diagnostics, or cross-tenant data.
- The UI is not an authorization boundary; every protected action is enforced by the server.

## Verified facts

- Account and personal tenant creation may complete independently of host enrollment.
- External identity is OpenID Connect; custom email/password credential handling is excluded from the initial design.
- The existing dashboard policy permits automatic refresh only at 60 seconds or longer.
- Lifecycle, reachability, and host setup are separate concepts.
- The existing UI design treats tenant dashboards as read-only and tenant performance data as consented and export-controlled.

## Risks

- Approval can become stale or be externally changed while a user keeps the page open.
- A staged host wizard can retain partial or obsolete checks unless server state invalidates invalid results.
- Tenant-facing errors can accidentally disclose internal addresses or operator diagnostics.
- A single sign-in surface can be unclear if provider state and tenant creation are not visibly resolved.
- Hosting access approval must never imply instance control or host-enrollment capability until server checks are complete.

## Tracked work

- Approval notifications: #75.
- Approval queue and moderation UI: #46.
- Team workspace invitation, management and naming: #40.
- OIDC provider and callback failures: #44 (implemented: a failed callback or provider outage shows a retry page with a link back to `/login`).
- Visual framework: #58.
- Host-enrollment steps, state machine and retry rules: #61.

## Visual system

- **Visual hierarchy**: The typographic, spatial, and contrast structure that identifies primary, secondary, actionable, and informational content. Avoid: decoration, marketing emphasis.
- **Operations density**: The amount of useful status and action information shown at once without sacrificing readability. Avoid: dashboard clutter, compactness.
- **Application shell**: The persistent navigation, workspace context, account controls, and page frame shared by tenant and admin surfaces. Avoid: landing page, marketing layout.
- **Quiet precision**: A restrained visual style based on exact spacing, crisp borders, legible hierarchy, and subtle motorsport cues rather than decorative racing graphics. Avoid: racing chrome, immersive theme.
- **Semantic state**: A status expressed through text and iconography using a consistent color and component grammar. Avoid: status color, badge only.

### Visual direction

Use a premium enterprise workspace with neutral light surfaces, crisp borders, cobalt accents, and balanced whitespace. Express racing character through quiet precision: strict spacing, subtle detail, and restrained semantic accent colors rather than carbon textures or decorative speed graphics.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Premium enterprise workspace | good | good | good | good | **Selected** |
| Dark motorsport console | good | good | mixed | good | Rejected |
| Immersive racing energy | mixed | mixed | poor | mixed | Rejected |

### Dashboard density and application shell

Use balanced workspace density and a persistent left sidebar with a compact top bar. On tablet, collapse the sidebar; on phone, use bottom navigation or a compact header menu. The shell must remain role-aware and expose only server-authorized destinations.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Persistent sidebar and balanced density | good | good | good | good | **Selected** |
| Top navigation with utility controls | mixed | mixed | mixed | good | Rejected |
| Standalone feature tabs | poor | poor | poor | mixed | Rejected |

### Authentication and dashboard hierarchy

The sign-in experience uses a centered authentication card with a compact brand rail, provider buttons, and an account/resume note. The overview begins with its page heading, shows the setup card only while setup is incomplete, and follows with availability and recent-session summaries.

| Choice | Result |
|---|---|
| Quiet, centered authentication card | **Selected** |
| Split-screen racing hero | Rejected |
| Full-screen marketing landing page | Rejected |
| Setup-first, availability-second, sessions-third dashboard | **Selected** |
| Equal-weight overview card grid | Rejected |
| One large status banner plus activity feed | Rejected |

### Typography and status language

Use a geometric humanist sans, compact headings, strong 500–700 weight hierarchy, and tabular numerals for metrics. Express status with icons and text: cobalt for primary action, teal for success, amber for warning or pending, red for failure, and neutral for unknown or stale states. Status color never carries meaning alone.

| Choice | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Geometric humanist sans with tabular numerals | good | good | good | good | **Selected** |
| Browser-native system sans | good | good | good | good | Rejected |
| Condensed display face | mixed | mixed | poor | mixed | Rejected |
| Icon plus text status with detail panel | good | good | good | good | **Selected** |
| Color dots and tooltip details | poor | poor | poor | good | Rejected |

### Surfaces and interaction

Use near-white and cool-gray surfaces, crisp 1px borders, minimal shadow, and restrained elevation. Use 120–180ms transitions, clear hover and focus states, skeleton or progress feedback, and reduced-motion support. Do not animate purely decorative elements or make state changes ambiguous.

| Choice | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Restrained borders and minimal elevation | good | good | good | good | **Selected** |
| Saturated surfaces and strong shadows | mixed | mixed | mixed | good | Rejected |
| Tinted section backgrounds and gradients | mixed | poor | mixed | mixed | Rejected |
| Short measured transitions with reduced motion | good | good | good | good | **Selected** |
| Large decorative page and card motion | mixed | mixed | mixed | mixed | Rejected |

### Component baseline

A small accessible component library should own buttons, inputs, cards, dialogs, tables, empty states, focus behavior, and semantic status components. Use strict design tokens for spacing, typography, radii, borders, elevation, and states. The library should start small and expand through repeated product needs rather than adopting a broad system and customizing it heavily.

| Option | User experience | Technical correctness | Risk | Cost | Result |
|---|---|---|---|---|---|
| Small accessible component library with tokens | good | good | good | mixed | **Selected** |
| Heavily customized broad design system | mixed | mixed | mixed | poor | Rejected |
| Page-level custom styles | poor | poor | poor | mixed | Rejected |
