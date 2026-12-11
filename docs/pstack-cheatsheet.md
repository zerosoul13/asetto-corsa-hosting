# pstack cheatsheet

pstack (v0.15.51, by Lauren Tan) is a Claude Code / Cursor plugin of agent workflows. Most skills run only when you type them (`/name`). Principles are names you drop into a prompt to steer the agent mid-task.

**If you remember one thing:** give `/poteto-mode` a goal and a way to check it.

```text
/poteto-mode the export writes duplicate rows when a retry lands mid-run. repro first, then fix and verify.
```

Not sure which skill fits? Ask `/poteto-help which skill should I use to <task>?`

## Entry points

| Command | What it does | Use when |
| --- | --- | --- |
| `/poteto-mode <goal>` | Picks a playbook, copies its steps into a todo list, calls other skills as needed, shows evidence | Default for any real task |
| `/poteto-help <question>` | Recommends a skill/playbook and hands you a prompt to send; does not start work | You don't know which skill fits |
| `/setup-pstack` | Writes the per-role model/budget rule (`~/.claude/rules/pstack-models.md`) | First install, or changing models |
| `/figure-it-out` | Builds an auditable playbook with a hypothesis loop and decision log | Large migrations, multi-part or unattended work no playbook fits |

## Understand the code (read-only)

| Command | What it does | Use when |
| --- | --- | --- |
| `/how` | Explains runtime flow, architecture, where code should live | "How does X work?", "Which package owns this?" |
| `/why` | Cited read on design decisions, tradeoffs, regressions | "Why is it built this way?", postmortems |
| `/teach` | Runs `how` + `why` and weaves one plain explanation | Onboarding onto a subsystem or change |
| `/recall` | Rebuilds your recent working context into a brief | Resuming work, "where did I leave off" |
| `/reframe` | Teaches the expert vocabulary for what you're building, rewrites your description | You lack the words for the problem |
| `/in-your-own-words` | Agent restates your goals and problem | Checking the agent understood you |
| `/sharpen` | Makes a task deeper (not bigger) and rewrites the prompt | Before sending a vague prompt |

## Design before code

| Command | What it does | Use when |
| --- | --- | --- |
| `/architect` | Traces affected systems, sketches 2 shapes (types, signatures, modules), picks the one with single ownership and least caller knowledge, stays in the loop during implementation | Non-trivial work where jumping to code locks in the wrong shape |
| `/arena` | N parallel candidates at the same task; cross-judge, pick a base, graft the best parts of the losers | One attempt would lock in the wrong shape |
| `/swarm` | Fans out N parallel workers, returns one report | Parallel coverage, races, exploration |
| `/interrogate` | Adversarial multi-model review; only findings proven by a run survive | Stress-testing a change or design |
| `/blast-radius` | Finds what a change could break beyond the diff and proves the safety claim by running code | Small diff you don't trust |
| `/statechart` | Checks a TLA+ model (TLC) or Lean 4 proof, draws it as Mermaid | Reviewing a formal model |

## Build and clean

| Command | What it does | Use when |
| --- | --- | --- |
| `/tdd` | Test-first loop | You asked for TDD, or the bug has a cheap local test |
| `/unslop` | Cuts AI tells from writing | Any prose: docs, PRs, comments |
| `/no-comments` | Spawns the Comment Sicko agent to delete needless comments and encode claimed constraints | Comment-heavy diffs |
| `/no-prose` | Replaces agent-facing prose rules with code, types, lints, tests | Bloated agent instructions |
| `/technical-writing` | Diátaxis + Google style + STE rules | Docs, RFCs, READMEs, PR descriptions |
| `typescript-best-practices` | TS conventions (auto-applies to `.ts`/`.tsx`) | Editing TypeScript |

## Verify and ship

| Command | What it does | Use when |
| --- | --- | --- |
| `/create-verification-skill` | Generates a project skill that drives your app like a user | No scripted way to prove UI/CLI/service behavior |
| `/maintain-verification-skill` | Audits that verification skill against the code | Periodically, after features land |
| `/create-formal-verification-skill` | Generates a project skill for formal verification (races, invariants, state machines) | Bugs tests rarely reach |
| `/maintain-formal-verification-skill` | Re-aligns models with changed code; classifies failures as drift vs. bug | After refactors touching verified code |
| `/benchmark-checklist` | Vets a perf number (limiter, noise, repeatability, did the work happen) | Before reporting a speedup or regression |
| `/show-me-your-work` | Keeps a TSV decision log (what, why, evidence, result) | Long or unattended runs |

## Catch up and communicate

| Command | What it does | Use when |
| --- | --- | --- |
| `/ketchup` | Plain-words summary of what changed + items waiting on you | Returning to a long chat |
| `/ketchup-video` | Same, as a short subtitled slide video | Same, visually |
| `/bro` | Restates the last message in plain language | The reply was too jargon-heavy |

## Make it yours

| Command | What it does | Use when |
| --- | --- | --- |
| `/automate-me` | Drafts/updates a personal `-mode` skill from your preferences and transcripts | Capture your working style |
| `/correct` | Turns repeated agent mistakes into architecture/types/lints/tests (docs last) | Each time you correct the agent |
| `/reflect` | Mines the transcript for learnings and edits existing skills | End of a session |
| `/make-bot-ui` | Builds a UI that wakes a Grok Bot via webhook, optionally on Tailscale | Niche: bot-triggering dashboards |

## `/poteto-mode` playbooks

You don't name these; `/poteto-mode` matches your goal to one.

| Group | Playbooks |
| --- | --- |
| Understand | Investigation, Runtime forensics, Trace forensics |
| Build | Feature, Bug fix, Refactoring, Prototype, Visual parity, Authoring a skill |
| Measure | Perf issue, Hillclimb, Eval |
| Ship | Opening a PR, Babysit, Shipping, Worktree cleanup |
| Long-running | Autonomous run, Autopilot-full, Autopilot-stack, Multi-phase plan, Session pickup, Pause safely |

## Principles (steer mid-task)

Drop the name in a prompt, e.g. "apply fix-root-causes" or "laziness protocol, smaller diff".

| Principle | One-liner |
| --- | --- |
| attack-the-premise | Two fixes on one premise failed? Test the premise first |
| boundary-discipline | Validate at the edges (CLI, config, network); trust internal types |
| build-the-lever | Build the script/codemod that does or proves the work |
| encode-lessons-in-structure | Repeating an instruction? Make it a lint, check, or script |
| exhaust-the-design-space | Novel decision? Prototype 2–3 options side by side |
| experience-first | Fewer polished features over more rough ones |
| explain-the-number | Know what limits a measurement before trusting it |
| fix-root-causes | Fix where it first went wrong, not where it surfaced |
| foundational-thinking | Get types and data shapes right before logic |
| guard-the-context-window | Route bulk output to subagents; keep summaries |
| laziness-protocol | Smallest diff; bias toward deletion |
| make-operations-idempotent | Re-running converges to the same state |
| migrate-callers-then-delete-legacy-apis | No compat layers; migrate and delete in one wave |
| minimize-reader-load | Collapse one-caller wrappers; shrink mutable scope |
| model-the-domain | Model state explicitly when code branches a lot |
| never-block-on-the-human | Don't ask permission for reversible work |
| outcome-oriented-execution | Converge on the target; skip throwaway intermediate states |
| prove-it-works | Verify on the real artifact, not "it compiles" |
| redesign-from-first-principles | New requirement? Redesign, don't bolt on |
| separate-before-serializing-shared-state | Remove sharing before adding locks |
| sequence-verifiable-units | Small steps that each end verified |
| subtract-before-you-add | Delete dead code first, then build |
| test-behavior-not-implementation | Assert what users observe |
| type-system-discipline | Make illegal states unrepresentable; parse at boundaries |

## Agents

| Agent | Role |
| --- | --- |
| `pstack:poteto-agent` | Subagent spawned by `/poteto-mode` playbook steps; reads the poteto-mode rules first |
| `pstack:comment-sicko` | Comment hater used by `/no-comments` |

## Model config

`/setup-pstack` writes per-role models. Current local setting (`~/.claude/rules/pstack-models.md`): default fan-out 3, budget medium; feature/refactor/bug-fix/perf/hillclimb on Opus high; arena runners and interrogate reviewers mix Fable, Opus, and the parent model; swarm workers on Opus medium.

Full guide: `~/.claude/plugins/cache/cursor-plugins/pstack/<version>/docs/guide/README.md`, or <https://github.com/cursor/plugins/tree/main/pstack>.
