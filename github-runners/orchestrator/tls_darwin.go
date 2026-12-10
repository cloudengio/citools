// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build darwin

package main

import (
	"fmt"

	"cloudeng.io/file"
	macoskeychain "cloudeng.io/macos/keychain/plugin"
	"cloudeng.io/security/keys/keychain/plugins"
)

// newSelfSignedKeychainFS returns a writable macOS keychain filesystem with
// UpdateInPlace enabled so missing self-signed certificate items are created
// and expired or mismatched ones can be replaced.
func newSelfSignedKeychainFS(cfg ICloudKeychainConfig) (file.ReadWriteFileFS, error) {
	kcCfg := cfg.Config
	kcCfg.UpdateInPlace = true
	opts, err := kcCfg.Options()
	if err != nil {
		return nil, fmt.Errorf("error creating writable keychain filesystem: %w", err)
	}
	opts = append(opts, plugins.WithWritable(true))
	fs, err := macoskeychain.NewFS(opts...)
	if err != nil {
		return nil, fmt.Errorf("error creating writable keychain filesystem: %w", err)
	}
	return fs, nil
}
