// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRunInDirsRunsOncePerDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	ctx := context.Background()
	for _, concurrent := range []bool{false, true} {
		dirs := []string{t.TempDir(), t.TempDir()}
		cmd := []string{"sh", "-c", "echo run >> out.txt", ";", "sh", "-c", "echo second >> out.txt"}
		if err := runInDirs(ctx, concurrent, dirs, "test", cmd, nil); err != nil {
			t.Fatalf("concurrent=%v: %v", concurrent, err)
		}
		for _, dir := range dirs {
			data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := string(data), "run\nsecond\n"; got != want {
				t.Errorf("concurrent=%v: %v: got %q, want %q", concurrent, dir, got, want)
			}
		}
	}
}
