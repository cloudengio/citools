// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build darwin

package main

import (
	"context"
	"fmt"

	"cloudeng.io/cmdutil"
	"cloudeng.io/cmdutil/keys"
	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/cmdutil/subcmd"
	"cloudeng.io/logging/ctxlog"
	macoscmdutil "cloudeng.io/macos/cmdutil"
	macoskeychain "cloudeng.io/macos/keychain/plugin"
	"cloudeng.io/webapp/webauth/jwtutil/jwtcmd"
)

type ICloudKeychainConfig struct {
	macoskeychain.Config `yaml:",inline"`
	Items                []string `yaml:"items" doc:"list of keychain item names to use for API keys (the value of the keychain items should be in cloudeng.io/cmdutil/keys.Info format)"`
}

// usesKeychain reports whether anything in the configuration reads or writes
// the keychain: the items loaded from it, or a self-signed certificate cached
// in it by the web UI or the JWT issuer. The keychain is set up only then, so
// that a keychain that cannot be reached does not stop a configuration that
// never uses it.
func (c Config) usesKeychain() bool {
	if len(c.ICloudKeychain.Items) > 0 || c.WebUI.TLSCerts.SelfSignedKeychainItem != "" {
		return true
	}
	return c.JWTIssuer != nil && c.JWTIssuer.TLSCerts.SelfSignedKeychainItem != ""
}

func withKeysPrehook(ctx context.Context) (context.Context, string, subcmd.PostHook, error) {
	id := "withKeysPrehook"
	postHook := func(ctx context.Context) (string, error) { return id, nil }

	ks := keys.NewInMemoryKeyStore()
	ctx = keys.ContextWithKeyStore(ctx, ks)
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return ctx, id, postHook, fmt.Errorf("no config in context")
	}

	if !cfg.usesKeychain() {
		return ctx, id, postHook, nil
	}
	kcCfg := cfg.ICloudKeychain.Config
	kcCfg.UpdateInPlace = true
	var err error
	ctx, err = macoscmdutil.WithKeychainFS(ctx, kcCfg)
	if err != nil {
		return ctx, id, postHook, fmt.Errorf("error creating keychain filesystem: %w", err)
	}

	if len(cfg.ICloudKeychain.Items) > 0 {
		ctx, err = loadKeychain(ctx, ks, cfg.ICloudKeychain)
		if err != nil {
			return ctx, id, postHook, fmt.Errorf("error loading keychain: %w", err)
		}
	}
	return ctx, id, postHook, nil
}

func loadKeychain(ctx context.Context, ims *keys.InMemoryKeyStore, cfg ICloudKeychainConfig) (context.Context, error) {
	if _, ok := keyscmd.ReadOnlyKeychainFSFromContext(ctx); !ok {
		return ctx, fmt.Errorf("no read-only keychain filesystem in context")
	}
	// Each item may hold a key store or a single key, eg. one written by
	// jwt create - | cloudeng-keychain write <item> -.
	if err := jwtcmd.LoadKeys(ctx, ims, nil, cfg.Items); err != nil {
		return ctx, err
	}
	if verbose() {
		ctxlog.Info(ctx, "loaded keychain items", "items", cfg.Items, "total keys", ims.Len())
	}
	if verbose() {
		for _, key := range ims.KeySpecs() {
			ctxlog.Info(ctx, "keychain item", "user", key.User, "id", key.ID)
		}
	}
	return ctx, nil
}
