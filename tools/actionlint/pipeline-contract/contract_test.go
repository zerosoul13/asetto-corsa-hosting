package pipelinecontract

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

var actionSHA = regexp.MustCompile(`^actions/[a-z0-9._-]+@[0-9a-f]{40}$`)

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate contract test source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(source), "../../.."))
}

func loadContract(t *testing.T) (workflow, ruleset) {
	t.Helper()
	root := repositoryRoot(t)
	wf, err := loadWorkflow(root)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := loadRuleset(root)
	if err != nil {
		t.Fatal(err)
	}
	return wf, rs
}

func TestWorkflowTriggersAndPermissions(t *testing.T) {
	wf, _ := loadContract(t)
	if len(wf.Permissions) != 0 {
		t.Fatalf("workflow permissions must stay empty by default, got %v", wf.Permissions)
	}

	pullRequest, ok := wf.On["pull_request"].(map[string]any)
	if !ok || !hasMainBranch(pullRequest["branches"]) {
		t.Fatal("CI must run for pull requests targeting main")
	}
	push, ok := wf.On["push"].(map[string]any)
	if !ok || !hasMainBranch(push["branches"]) {
		t.Fatal("CI must run for pushes to main")
	}
	if _, ok := wf.On["merge_group"]; !ok {
		t.Fatal("CI must run for merge queue groups")
	}
}

func hasMainBranch(value any) bool {
	branches, ok := value.([]any)
	if !ok {
		return false
	}
	for _, branch := range branches {
		if branch == "main" {
			return true
		}
	}
	return false
}

func TestRequiredChecksMatchTheGateJobs(t *testing.T) {
	wf, rs := loadContract(t)
	expected := map[string]bool{
		"changes": true, "lint": true, "test": true, "integration": true,
		"tla": true, "mutation": true, "vulncheck": true,
		"dependency-review": true, "secret-scan": true,
	}

	var required []string
	for _, rule := range rs.Rules {
		if rule.Type == "required_status_checks" {
			if !rule.Parameters.StrictRequiredStatusChecks {
				t.Fatal("required status checks must use strict policy")
			}
			for _, check := range rule.Parameters.RequiredStatusChecks {
				required = append(required, check.Context)
			}
		}
	}
	actual := make(map[string]bool, len(required))
	for _, name := range required {
		if actual[name] {
			t.Fatalf("duplicate required status check %q", name)
		}
		actual[name] = true
	}
	for name := range expected {
		job, ok := wf.Jobs[name]
		if !ok {
			t.Errorf("required gate job %q is missing", name)
			continue
		}
		if job.Name != name {
			t.Errorf("job %q reports check name %q; ruleset expects %q", name, job.Name, name)
		}
		if !actual[name] {
			t.Errorf("job %q is not required by the main ruleset", name)
		}
	}
	for name := range actual {
		if !expected[name] {
			t.Errorf("ruleset requires unexpected status check %q", name)
		}
	}

	if _, required := actual["scorecard"]; required {
		t.Error("report-only scorecard must not become a required check")
	}
	if _, ok := wf.Jobs["scorecard"]; !ok {
		t.Error("report-only scorecard job is missing")
	}
}

func TestContractTestsRunInCI(t *testing.T) {
	wf, _ := loadContract(t)
	for _, action := range wf.Jobs["lint"].Steps {
		if action.Name != "CI pipeline contract tests" {
			continue
		}
		if action.WorkingDirectory != "tools/actionlint" {
			t.Errorf("contract tests run from %q, want tools/actionlint", action.WorkingDirectory)
		}
		if strings.TrimSpace(action.Run) != "go test ./..." {
			t.Errorf("contract test step runs %q, want go test ./...", action.Run)
		}
		return
	}
	t.Fatal("lint job does not run the CI pipeline contract tests")
}

func TestGateJobsAreWiredAndRunTheirChecks(t *testing.T) {
	wf, _ := loadContract(t)
	gatedJobs := []string{
		"changes", "lint", "test", "integration", "tla", "mutation",
		"scorecard", "vulncheck", "dependency-review", "secret-scan",
	}
	for _, name := range gatedJobs {
		job := wf.Jobs[name]
		var commands strings.Builder
		hasCheckout := false
		hasRun := false
		for _, action := range job.Steps {
			if strings.HasPrefix(action.Uses, "actions/") && !actionSHA.MatchString(action.Uses) {
				t.Errorf("job %q uses an unpinned action %q", name, action.Uses)
			}
			if strings.HasPrefix(action.Uses, "actions/checkout@") {
				hasCheckout = true
			}
			if strings.TrimSpace(action.Run) != "" {
				hasRun = true
				commands.WriteString(action.Run)
				commands.WriteByte('\n')
			}
		}
		if !hasCheckout {
			t.Errorf("job %q does not check out the source it validates", name)
		}
		if !hasRun {
			t.Errorf("job %q has no executable check", name)
		}

		switch name {
		case "changes":
			if job.Needs != "" || job.If != "" {
				t.Error("changes classifier must always run independently")
			}
			if job.Outputs["docs_only"] != "${{ steps.classify.outputs.docs_only }}" {
				t.Errorf("changes job does not expose the classifier output: %v", job.Outputs)
			}
			checkout := findCheckout(job)
			if fmt.Sprint(checkout.With["fetch-depth"]) != "0" {
				t.Error("changes job must fetch full history for event base SHAs")
			}
		case "secret-scan":
			if job.Needs != "" || job.If != "" {
				t.Error("secret scan must run on documentation-only changes too")
			}
		default:
			if job.Needs != "changes" {
				t.Errorf("job %q must depend on changes, got needs=%q", name, job.Needs)
			}
			if !strings.Contains(job.If, "needs.changes.outputs.docs_only != 'true'") {
				t.Errorf("job %q does not skip only documentation-only changes: %q", name, job.If)
			}
		}
	}

	expectedCommands := map[string][]string{
		"lint":              {"go mod tidy -diff", "go vet ./...", "golangci-lint run ./...", "actionlint"},
		"test":              {"go test -race -shuffle=on -count=1 ./..."},
		"integration":       {"go test -race -shuffle=on -count=10 ./internal/lifecycle/..."},
		"tla":               {"tlc2.TLC", "-config Lifecycle.cfg Lifecycle.tla"},
		"mutation":          {"--threshold-efficacy 70", "--threshold-mcover 80", "./internal/lifecycle"},
		"scorecard":         {"go test -count=1 -coverprofile=", "gocyclo", "gremlins unleash", "go run ./tools/scorecard report"},
		"vulncheck":         {"govulncheck -show verbose ./..."},
		"dependency-review": {"go mod verify", "govulncheck -scan package ./..."},
		"secret-scan":       {"gitleaks git --redact --no-banner ."},
	}
	for name, fragments := range expectedCommands {
		var commands strings.Builder
		for _, action := range wf.Jobs[name].Steps {
			commands.WriteString(action.Run)
			commands.WriteByte('\n')
		}
		for _, fragment := range fragments {
			if !strings.Contains(commands.String(), fragment) {
				t.Errorf("job %q no longer runs expected check fragment %q", name, fragment)
			}
		}
	}

	classifier := findStep(wf.Jobs["changes"], "classify")
	for _, eventBase := range []string{
		"github.event.pull_request.base.sha",
		"github.event.merge_group.base_sha",
		"github.event.before",
	} {
		if !strings.Contains(classifier.Env["BASE_SHA"], eventBase) {
			t.Errorf("classifier BASE_SHA does not handle %s", eventBase)
		}
	}
}

func findCheckout(job job) step {
	for _, action := range job.Steps {
		if strings.HasPrefix(action.Uses, "actions/checkout@") {
			return action
		}
	}
	return step{}
}

func findStep(job job, id string) step {
	for _, action := range job.Steps {
		if action.ID == id {
			return action
		}
	}
	return step{}
}

func TestDocsOnlyClassifierAgainstGitDiffs(t *testing.T) {
	wf, _ := loadContract(t)
	classifier := findStep(wf.Jobs["changes"], "classify")
	if classifier.Run == "" {
		t.Fatal("changes job is missing its classifier script")
	}

	tests := []struct {
		name     string
		changes  []fileChange
		baseSHA  string
		expected string
	}{
		{
			name: "supported documentation extensions",
			changes: []fileChange{
				{path: "docs/guide.md", content: "docs"},
				{path: "docs/guide.markdown", content: "docs"},
				{path: "docs/guide.mdx", content: "docs"},
				{path: "docs/guide.rst", content: "docs"},
				{path: "docs/guide.adoc", content: "docs"},
			},
			expected: "true",
		},
		{
			name: "code and workflow changes",
			changes: []fileChange{
				{path: "internal/new.go", content: "package internal"},
				{path: ".github/workflows/example.yml", content: "name: example"},
			},
			expected: "false",
		},
		{
			name: "mixed documentation and code",
			changes: []fileChange{
				{path: "docs/guide.md", content: "docs"},
				{path: "main.go", content: "package main // changed"},
			},
			expected: "false",
		},
		{
			name: "code renamed to documentation",
			changes: []fileChange{
				{path: "main.go", remove: true},
				{path: "docs/main.md", content: "renamed"},
			},
			expected: "false",
		},
		{
			name:     "empty diff",
			expected: "false",
		},
		{
			name:     "missing push base",
			baseSHA:  strings.Repeat("0", 40),
			changes:  []fileChange{{path: "docs/guide.md", content: "docs"}},
			expected: "false",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo, base, head := gitFixture(t, test.changes)
			if test.baseSHA != "" {
				base = test.baseSHA
			}
			got := runClassifier(t, repo, classifier.Run, base, head)
			if got != test.expected {
				t.Fatalf("docs_only=%s, want %s", got, test.expected)
			}
		})
	}
}

type fileChange struct {
	path    string
	content string
	remove  bool
}

func gitFixture(t *testing.T, changes []fileChange) (repo, base, head string) {
	t.Helper()
	repo = t.TempDir()
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Pipeline Contract Test")
	runGit(t, repo, "config", "user.email", "pipeline-contract@example.invalid")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	writeFixtureFile(t, repo, "README.md", "base documentation\n")
	writeFixtureFile(t, repo, "main.go", "package main\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "base")
	base = runGit(t, repo, "rev-parse", "HEAD")

	for _, change := range changes {
		path := filepath.Join(repo, change.path)
		if change.remove {
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove fixture file %s: %v", change.path, err)
			}
			continue
		}
		writeFixtureFile(t, repo, change.path, change.content)
	}
	if len(changes) == 0 {
		return repo, base, base
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "change")
	head = runGit(t, repo, "rev-parse", "HEAD")
	return repo, base, head
}

func writeFixtureFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create fixture directory for %s: %v", name, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture file %s: %v", name, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func runClassifier(t *testing.T, repo, script, base, head string) string {
	t.Helper()
	runnerTemp := t.TempDir()
	outputPath := filepath.Join(runnerTemp, "github-output")
	if err := os.WriteFile(outputPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "-c", script)
	command.Dir = repo
	environment := os.Environ()
	overrides := map[string]bool{
		"BASE_SHA": true, "GITHUB_SHA": true,
		"GITHUB_OUTPUT": true, "RUNNER_TEMP": true,
	}
	filteredEnvironment := make([]string, 0, len(environment)+len(overrides))
	for _, variable := range environment {
		key, _, _ := strings.Cut(variable, "=")
		if !overrides[key] {
			filteredEnvironment = append(filteredEnvironment, variable)
		}
	}
	command.Env = append(filteredEnvironment,
		"BASE_SHA="+base,
		"GITHUB_SHA="+head,
		"GITHUB_OUTPUT="+outputPath,
		"RUNNER_TEMP="+runnerTemp,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("classifier failed: %v\n%s", err, output)
	}
	output, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if value, ok := strings.CutPrefix(line, "docs_only="); ok {
			return value
		}
	}
	t.Fatalf("classifier did not write docs_only output: %q", output)
	return ""
}
