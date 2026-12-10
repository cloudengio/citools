// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"fmt"
	"strings"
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

// Config holds the configuration for ghpr.
type Config struct {
	Prompt   string            `yaml:"prompt,omitempty" doc:"the prompt instructions used to summarize diffs"`
	Prompts  map[string]string `yaml:"prompts,omitempty" doc:"tool-specific prompt instructions, keyed by tool name (e.g. claude, agy)"`
	CreatePR CreatePRConfig    `yaml:"create_pr,omitempty" doc:"configuration for the create-pr command"`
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
	return nil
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
