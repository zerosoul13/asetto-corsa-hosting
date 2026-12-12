# Workflows waiting for approval

These two files are **not active**. GitHub only runs workflows from `.github/workflows/`, so
nothing here executes. They are kept in this folder because writing to `.github/workflows/` needs
the operator's approval.

To turn them on, move each file into `.github/workflows/` and commit it there:

- `pages.yml` — publishes the codebase map at `/` and the shipyard at `/shipyard/`. It replaces the
  current `pages.yml`, keeping the existing root URL working by laying the map at the artifact root.
- `shipyard.yml` — daily job that re-runs `node tools/shipyard/build.mjs` and opens a pull request
  when the snapshot moved. It opens a PR rather than pushing, because the `main` ruleset requires
  one and a bot push would fail the required checks.

Both were written without a local YAML parser available, so they have not been validated by
`actionlint`. The shell blocks were syntax-checked with `bash -n`. Expect to fix small things on the
first run.
