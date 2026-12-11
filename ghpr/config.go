// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"fmt"
	"strings"
	"time"
)

// PreHookConfig configures a shell command to run before create-pr commits
// changes or creates a pull request.
type PreHookConfig struct {
	Name    string `yaml:"name,omitempty" doc:"optional name for the pre-hook used in log and error messages"`
	Command string `yaml:"command" doc:"shell command to execute (via sh -c) in the repository root"`
	Dir     string `yaml:"dir,omitempty" doc:"working directory for the command, relative to the repository root (or absolute); defaults to the repository root"`
}

// CreatePRConfig holds configuration specific to the create-pr command.
type CreatePRConfig struct {
	PreHooks []PreHookConfig `yaml:"pre_hooks,omitempty" doc:"commands to run before create-pr commits uncommitted changes or creates the pull request"`
}

// PRDashboardConfig holds configuration for the pr-dashboard command.
type PRDashboardConfig struct {
	Repos        []string      `yaml:"repos,omitempty" doc:"list of GitHub repositories in owner/repo format to monitor"`
	PollInterval time.Duration `yaml:"poll_interval,omitempty" doc:"how often to poll the GitHub API for active pull requests (default 30s)"`
	ListenAddr   string        `yaml:"listen_address,omitempty" doc:"HTTP listen address for the dashboard web UI (default 127.0.0.1:0, a free port)"`
	GitHubAPIURL string        `yaml:"github_api_url,omitempty" doc:"base URL for the GitHub API (default https://api.github.com)"`
}

// Config holds the configuration for ghpr.
type Config struct {
	Prompt      string            `yaml:"prompt,omitempty" doc:"the prompt instructions used to summarize diffs"`
	Prompts     map[string]string `yaml:"prompts,omitempty" doc:"tool-specific prompt instructions, keyed by tool name (e.g. claude, agy)"`
	CreatePR    CreatePRConfig    `yaml:"create_pr,omitempty" doc:"configuration for the create-pr command"`
	PRDashboard PRDashboardConfig `yaml:"pr_dashboard,omitempty" doc:"configuration for the pr-dashboard command"`
}

// Validate checks that the configuration is valid.
func (c *Config) Validate() error {
	if len(c.Prompts) == 0 && len(strings.TrimSpace(c.Prompt)) == 0 {
		return fmt.Errorf("prompt must not be empty")
	}
	if c.Prompt != "" && len(strings.TrimSpace(c.Prompt)) == 0 {
		return fmt.Errorf("prompt must not be empty")
	}
	for tool, prompt := range c.Prompts {
		if len(strings.TrimSpace(prompt)) == 0 {
			return fmt.Errorf("prompt for %q must not be empty", tool)
		}
	}
	for i, h := range c.CreatePR.PreHooks {
		if strings.TrimSpace(h.Command) == "" {
			if h.Name != "" {
				return fmt.Errorf("create_pr.pre_hooks[%d] (%s): command must not be empty", i, h.Name)
			}
			return fmt.Errorf("create_pr.pre_hooks[%d]: command must not be empty", i)
		}
	}
	if c.PRDashboard.PollInterval < 0 {
		return fmt.Errorf("pr_dashboard.poll_interval must not be negative")
	}
	for i, repo := range c.PRDashboard.Repos {
		if _, _, err := splitOwnerRepo(repo); err != nil {
			return fmt.Errorf("pr_dashboard.repos[%d]: %w", i, err)
		}
	}
	return nil
}

func splitOwnerRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("invalid repository %q: expected owner/repo", repo)
	}
	return owner, name, nil
}

// PromptFor returns the prompt for the specified tool, falling back to Prompt
// and then defaultInstructions if unset.
func (c *Config) PromptFor(tool string) string {
	if c.Prompts != nil {
		if p, ok := c.Prompts[tool]; ok && strings.TrimSpace(p) != "" {
			return p
		}
	}
	if strings.TrimSpace(c.Prompt) != "" {
		return c.Prompt
	}
	return defaultInstructions
}
