# GitHub Actions Quality Gates for the Go Hosting Platform

## Summary

Use GitHub Actions with three dedicated, long-lived private Linux runners on the maintainer's host, each executing one job at a time. Protect `main` with a GitHub ruleset requiring named pull-request checks and disallow ordinary direct pushes. From the first Go component, require formatting, vet/lint, unit tests including race checks, service integration tests, bounded TLA+ lifecycle model checking, targeted mutation testing, vulnerability and dependency checks, and secret scanning. Require maintainer approval before code from forks or first-time contributors runs on these persistent runners, and provide no secrets to pull-request jobs by default. Keep the runners isolated from production with no inbound access and restricted outbound access. Set GitHub token permissions read-only by default and pin third-party Actions to full commit SHAs.

## Terms

- **Self-hosted runner**: A private Linux VM registered to GitHub Actions that executes repository workflows under the platform team's control. Avoid: *GitHub-hosted runner*, *production host*.
- **Required check**: A named pull-request workflow job that GitHub branch protection requires to pass before merge. Avoid: *advisory workflow*, *manual check*.
- **Untrusted pull request**: A contribution from a fork or first-time contributor that has not been approved to execute on the private runner. Avoid: *trusted workflow*, *secret-enabled job*.

## Why

The goal is quality gates “from the get-go,” a self-hosted runner “so our tasks run privately,” integration with GitHub, and Go “from the start.” This design makes reliability and security checks enforceable merge requirements while limiting what repository code can do on a persistent private machine.

## Locked Decisions

### Persistent single-job runners

The maintainer's host now runs three persistent runners (#105), each in its own container with its own state volume and `/tmp`, and each still running only one job at a time. This replaces the earlier one-runner decision because queue time dominated (#72). The runners share a host, so this increases capacity without providing separate VM-level host boundaries. Persistence means workspace cleanup alone is not a security boundary; maintainers must approve untrusted contributions, isolate the host, and maintain an explicit image and state rebuild policy. For image and state maintenance, see the [runner maintenance routine](private-github-runner.md#maintenance-routine).

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| A. Disposable private VM per job | mixed | good | good | mixed |
| B. Dedicated persistent VM, one job at a time | good | good | mixed | good |
| **C. Three containers on a shared persistent host, one job each** | good | mixed | poor | good |

A lost for the initial setup because per-job provisioning adds infrastructure and startup work. Its isolation is stronger and may be revisited if a practical VM lifecycle is available. The shared-host container tradeoff in C is accepted to reduce queue time; containers do not provide the same clean host boundary as separate VMs and can leave cross-job residue.

### Persistent-runner trust boundary

Require maintainer approval before untrusted or first-time contributor code runs on the private runner. Pull-request jobs receive no secrets by default. Review workflow changes as executable code because pull requests can modify workflow definitions, scripts, dependencies, and tests.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Approval before untrusted code; no PR secrets by default** | mixed | good | good | good |
| B. Separate disposable private VMs for untrusted PRs | mixed | good | good | mixed |
| C. Run all PRs on the persistent runner and rely on cleanup | good | mixed | poor | good |

B lost for the initial setup because it requires a second runner lifecycle and network boundary. Revisit it if external contributions become frequent enough that approval delays are a meaningful burden. C lost because cleanup does not remove all persistence or prevent access to the runner's private network.

### Isolated Linux runner

Use a private Linux VM runner for required Go, TLA+, and process-adapter integration gates. Place it in an isolated private network with no inbound access, no route to production, and outbound access limited to GitHub plus approved dependency and artifact sources. The Windows real-server smoke check remains opt-in until a Windows runner is justified. The Linux runner matches the intended Linux VM hosting target, while the core Go checks do not require a proprietary game-server installation.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Isolated private Linux runner; Windows smoke test optional** | good | good | good | good |
| B. Private Windows runner first, migrate CI later | mixed | mixed | mixed | mixed |
| C. Linux and Windows runners from the start | good | good | good | poor |

B lost because it delays validation on the intended Linux platform. C lost because a second runner adds cost before Windows-specific CI value has been established. A is the best on every axis for the initial gates, with no meaningful sacrifice in this choice.

### GitHub-enforced quality gates

Use a GitHub ruleset on `main` that requires the `changes` classifier and all named quality-check jobs for pull requests, and disallows ordinary direct pushes. The classifier skips quality jobs only when every changed file is Markdown, MDX, reStructuredText, or AsciiDoc; other changes run all quality jobs. Skipped jobs are successful required checks, while the required classifier prevents a classification failure from bypassing the gates. No merge should proceed when a required job is missing, pending, or failing. Configure GitHub's selected merge method and bypass permissions deliberately; see [Review approvals and bypass](#review-approvals-and-bypass).

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Require named checks and disallow ordinary direct pushes** | mixed | good | good | good |
| B. Allow maintainers to merge without checks by default | good | mixed | mixed | good |
| C. Publish results but rely on team convention | good | poor | poor | good |

B lost because a bypass path weakens the requested quality bar. C lost because workflow results without branch enforcement can be accidentally ignored.

#### Review approvals and bypass

Decided in #73 (2026-12-12):

- Every pull request into `main` needs **1 approving review**. Stale approvals are dismissed on push, and review threads must be resolved.
- Workflow runs from **all outside contributors** need maintainer approval before they start on the private runners.
- Repository **admins** are the only bypass actors, in `pull_request` mode: they can merge a pull request that lacks an approval, but they cannot push to `main` directly. The bypass covers the whole ruleset, required status checks and the up-to-date rule included, so GitHub does not stop an admin merge with red or missing checks: merging only once every check is green, with the owner's OK, is a practice, not an enforced rule. GitHub records each bypass in the ruleset insights.

GitHub does not let an author approve their own pull request. While the project has a single active maintainer, that maintainer merges their own pull requests through the admin bypass, and does so only when all required checks are green. Contributor pull requests still need the maintainer's approving review.

### Isolated runner network

The intended boundary is no inbound access, no production route, and outbound
access limited to GitHub and necessary dependency/artifact sources. The current
runner does not yet enforce outbound restrictions. See the [outbound allowlist
design](private-github-runner.md#outbound-allowlist-design) for the proposal and
rollout status. The runner must not reach live application services. Design any
future deployment jobs separately, with a trusted workflow and narrow,
short-lived credentials.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Isolated subnet, restricted egress, no production route** | mixed | good | good | mixed |
| B. Access to private application network and live services | good | mixed | poor | mixed |
| C. Unrestricted inbound and outbound traffic | good | poor | poor | good |

B lost because build code does not need production access and live services would expand the impact of a compromised workflow. C lost because a private VM is not safe merely by being private if arbitrary inbound or outbound access is allowed. The recommended network controls add some allowlist and cache maintenance.

### Workflow permissions and action dependencies

Set `permissions: {}` or an equivalent read-only baseline at workflow scope. Grant only the specific read permissions required by jobs; give write permissions only to separate, trusted jobs that demonstrably need them. Pin third-party Actions to full commit SHAs and document the upstream release/tag in a comment or dependency record so updates are reviewable. Do not execute privileged `pull_request_target` workflows with untrusted pull-request content checked out or run.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Read-only default, narrow trusted writes, full-SHA action pins** | mixed | good | good | mixed |
| B. Default token permissions and version-tag pins | good | mixed | mixed | good |
| C. Broad write permissions for every workflow | good | poor | poor | good |

B lost because default permissions can change and a mutable tag can point to different code later. C lost because it gives every workflow unnecessary authority. A adds routine permission review and SHA-update work, accepted to reduce workflow supply-chain and token blast radius.

## Routine Choices

- **Blocking Go checks**: Run formatting verification, `go vet`, a pinned Go linter, and the complete Go test suite including race-enabled tests on pull requests.
- **Documentation-only changes**: Run the required change classifier, but skip the quality jobs when every changed path has a Markdown, MDX, reStructuredText, or AsciiDoc extension. `secret-scan` always runs, because docs are where secrets leak (example configs, pasted commands) and the scan takes seconds. Any code, workflow, configuration, or other non-documentation change runs the full set of quality jobs. A skipped job reports as a successful required check, so `changes` is itself required: if classification fails, the merge is blocked instead of every gate being skipped (#69).
- **Integration tests**: Test service behavior and UI status together through a fakeable game-process adapter. Do not require the real Assetto Corsa server for every pull request.
- **Formal and mutation checks**: Run the bounded TLA+ lifecycle model and targeted mutation tests against the lifecycle state/command core as required checks from the first implementation. Keep the model state space and mutation scope bounded to maintain useful turnaround.
- **Security checks**: Require Go vulnerability scanning (for example, `govulncheck`), dependency review, and secret scanning. Block new actionable findings; document and explicitly baseline any accepted existing finding rather than silently ignoring it.
- **Windows and Linux smoke tests**: Keep the real game-server smoke test opt-in on Windows for the initial PoC. When Linux hosting feasibility is validated, add a Linux VM smoke test before serving hosted tenants from that runtime.
- **Runner concurrency**: The maintainer's host runs three persistent runners (#105), each limited to one job at a time in its own container, state volume, and `/tmp`. This replaces the one-runner decision because queue time dominated (#72). Reassess capacity and suite duration before adding more runners or parallelism.
- **Secrets**: No repository or environment secrets in ordinary pull-request checks. Any future secret-bearing trusted workflow must be separated, explicitly approved, and granted only the minimal secret and permission required.

## Releases

Version tags trigger a release workflow on the private runner. Only its release job receives `contents: write`; it publishes Windows and Linux hostd archives with SHA-256 checksums after tests pass.

## Quality scorecard

Tracked in #68.

The `scorecard` CI job measures three things per package and in total, and compares them with the committed `quality/baseline.json`:

- `coverage/<pkg>`: statement coverage from `go test -coverprofile`.
- `cyclo-avg/<pkg>`, `cyclo-max/<pkg>`, `cyclo-over15/<pkg>`: the mean and maximum cyclomatic complexity, and the number of functions over 15, from the pinned `gocyclo` (test files excluded).
- `mutation/<pkg>`: gremlins test efficacy for `internal/lifecycle`, `internal/configapply`, `internal/servercfg`, and `internal/cmcontent`. The run adds about 90 seconds.

The job writes a table of every metric, and the five most complex functions, to the job summary. Each metric is improved, same, regressed, new, or missing. A metric regresses when it is worse than the baseline by more than its family's tolerance in `tolerance` (default 0).

The scorecard enforces: `"enforce": true`, and `scorecard` is a required check (#68). A regression fails the job and blocks the merge. An unreadable tool output fails the job too. A missing metric fails the job like a regression, so measuring less cannot pass the gate; a pull request that deletes a package deletes its baseline keys too. New packages show as new metrics and pass; add them to the baseline with `update`.

Enforcement started after mutation scores held identical across 8 consecutive `main` runs and coverage held identical across repeated runs of one commit. To pause it, set `"enforce": false` and remove `scorecard` from the ruleset's required checks.

To raise the baseline after a change improves a number, regenerate the tool outputs as the job does, then run `go run ./tools/scorecard update` with the same `-baseline`, `-cover`, `-cyclo`, and `-mutation` flags. `update` only moves a metric toward better and adds new metrics. Commit the result. Never lower a baseline value to pass a pull request. Fix the regression instead.

## Verified Facts

- The platform brief already selects Go, a bounded TLA+ lifecycle model, service-to-UI integration tests, and targeted lifecycle mutation testing.
- The platform's immediate process proof is Windows-based; Linux VMs are the intended service-provider target after compatibility and operational feasibility review.
- The repository did not yet contain application code or workflow configuration when this design interview began.

## Risks

- A persistent self-hosted runner can retain state outside the workspace. Workspace cleanup is useful hygiene but not equivalent to destroying and recreating the machine. Document host rebuild cadence, patching, runner registration-token handling, service identity, and disk cleanup before relying on it.
- A workflow change can alter the checks that GitHub sees. Protect workflow files with code review/CODEOWNERS and make required status-check job names stable; test ruleset behavior before relying on it.
- GitHub branch rulesets, required checks, dependency review, and secret scanning availability/configuration can depend on repository visibility and plan. Verify feature availability in the target repository and do not silently substitute advisory checks for required ones.
- Restricted egress may break uncached Go modules or action downloads. Maintain an explicit allowlist or trusted cache; do not resolve this by opening unrestricted egress.
- For action SHA updates and vulnerability review, see the [runner maintenance routine](private-github-runner.md#maintenance-routine).
- A Go race test does not prove correctness on every target OS, and TLA+ only checks the modeled state space. Keep the fake-adapter integration checks and add Linux runtime smoke coverage before Linux production use.
- Mutation testing and formal checking can make feedback slow. Measure job duration and only parallelize after ensuring the runner and checks remain isolated and deterministic.

## Tracked work

- Per-job VMs, Windows runner and deploy workflow: #78.
- Measurement and thresholds: #72.
- Runner patch and rebuild routine: #71.
- Outbound allowlist: #70.
- Linux smoke test in CI: #54.
- Scorecard enforcement: #68.
