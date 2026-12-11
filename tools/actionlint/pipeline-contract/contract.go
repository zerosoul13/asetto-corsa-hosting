package pipelinecontract

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v4"
)

type workflow struct {
	On          map[string]any `yaml:"on"`
	Jobs        map[string]job `yaml:"jobs"`
	Permissions map[string]any `yaml:"permissions"`
}

type job struct {
	Name    string            `yaml:"name"`
	Needs   string            `yaml:"needs"`
	If      string            `yaml:"if"`
	Outputs map[string]string `yaml:"outputs"`
	Steps   []step            `yaml:"steps"`
}

type step struct {
	ID               string            `yaml:"id"`
	Name             string            `yaml:"name"`
	Uses             string            `yaml:"uses"`
	Run              string            `yaml:"run"`
	WorkingDirectory string            `yaml:"working-directory"`
	With             map[string]any    `yaml:"with"`
	Env              map[string]string `yaml:"env"`
}

type ruleset struct {
	Rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			StrictRequiredStatusChecks bool `json:"strict_required_status_checks_policy"`
			RequiredStatusChecks       []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	} `json:"rules"`
}

func loadWorkflow(root string) (workflow, error) {
	var result workflow
	path := filepath.Join(root, ".github", "workflows", "ci.yml")
	content, err := os.ReadFile(path)
	if err != nil {
		return result, fmt.Errorf("read %s: %w", path, err)
	}
	if err := yaml.Unmarshal(content, &result); err != nil {
		return result, fmt.Errorf("parse %s: %w", path, err)
	}
	return result, nil
}

func loadRuleset(root string) (ruleset, error) {
	var result ruleset
	path := filepath.Join(root, ".github", "rulesets", "main.json")
	content, err := os.ReadFile(path)
	if err != nil {
		return result, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(content, &result); err != nil {
		return result, fmt.Errorf("parse %s: %w", path, err)
	}
	return result, nil
}
