// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build !darwin

package main

import (
	"fmt"

	"cloudeng.io/file"
)

func newSelfSignedKeychainFS(_ ICloudKeychainConfig) (file.ReadWriteFileFS, error) {
	return nil, fmt.Errorf("keychain self-signed certificate storage is only supported on macOS")
}
