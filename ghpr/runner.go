// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Runner runs an external command. Everything ghpr does to a repository or to
// GitHub goes through one, so that the commands can be tested without a
// repository, a network, or an agent.
type Runner interface {
	// Run runs name with args, writes stdin to its standard input when it is
	// not empty, and returns its standard output. The error reports the
	// command's standard error, since that is where git and gh say what went
	// wrong.
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

type envRunner interface {
	RunEnv(ctx context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, error)
}

// HookRunner runs a create-pr pre-hook: the shell script, in dir, with env
// added to the environment, and its output written to stdout and stderr as it
// is produced. Unlike Runner's, the output is not captured: a hook is a script
// that the user wrote and is watching, rather than a command whose output is
// ghpr's to interpret, and the directory is not optional.
type HookRunner interface {
	RunHook(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, script string) error
}

func runWithEnv(ctx context.Context, r Runner, env []string, stdin []byte, name string, args ...string) ([]byte, error) {
	if len(env) > 0 {
		if er, ok := r.(envRunner); ok {
			return er.RunEnv(ctx, env, stdin, name, args...)
		}
	}
	return r.Run(ctx, stdin, name, args...)
}

// execRunner runs commands with os/exec.
type execRunner struct{}

func (e execRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	return e.RunEnv(ctx, nil, stdin, name, args...)
}

// RunHook runs script with sh in dir, which has to be a directory: one that
// is not is reported as such, rather than as the error of a command that could
// not be started.
func (execRunner) RunHook(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, script string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("its directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("its directory %v is not a directory", dir)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// The script's own output, on stderr, says why it failed, so the error is
	// only the exit status: repeating the script here would say nothing more.
	return cmd.Run()
}

func (execRunner) RunEnv(ctx context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return stdout.Bytes(), fmt.Errorf("%v: %w: %v", commandLine(name, args), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("%v: %w", commandLine(name, args), err)
	}
	return stdout.Bytes(), nil
}

// commandLine renders a command for an error message or a dry run. It is for
// reading, not for re-running: an argument containing a space is quoted, but
// nothing is escaped.
func commandLine(name string, args []string) string {
	var sb strings.Builder
	sb.WriteString(name)
	for _, arg := range args {
		sb.WriteByte(' ')
		// An empty argument has to be quoted or it would vanish, leaving a
		// flag that takes a value looking as though it was given none.
		if arg == "" || strings.ContainsAny(arg, " \t\n") {
			fmt.Fprintf(&sb, "%q", arg)
			continue
		}
		sb.WriteString(arg)
	}
	return sb.String()
}

// formatCommand renders a command along with any standard input that would be
// fed to it, formatted as a shell command.
func formatCommand(stdin []byte, name string, args ...string) string {
	cmd := commandLine(name, args)
	if len(stdin) == 0 {
		return cmd
	}
	in := string(stdin)
	if !strings.HasSuffix(in, "\n") {
		in += "\n"
	}
	eof := "EOF"
	if strings.Contains(in, "\nEOF") {
		eof = "GHPR_DIFF_EOF"
	}
	return fmt.Sprintf("%v << '%s'\n%s%s", cmd, eof, in, eof)
}

// dryRunner reports what would be run without running it, and is used for
// --dry-run. Commands that only read are still run, since a dry run has to
// be able to say what it would have done: it is the Runner handed to the
// parts of ghpr that change something.
type dryRunner struct {
	announce func(string)
}

func (d dryRunner) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	d.announce(commandLine(name, args))
	return nil, nil
}

func (d dryRunner) RunEnv(_ context.Context, _ []string, _ []byte, name string, args ...string) ([]byte, error) {
	d.announce(commandLine(name, args))
	return nil, nil
}

func (d dryRunner) RunHook(_ context.Context, _ string, _ []string, _, _ io.Writer, script string) error {
	d.announce(commandLine("sh", []string{"-c", script}))
	return nil
}
