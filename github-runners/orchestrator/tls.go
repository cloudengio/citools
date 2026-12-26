// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"crypto/tls"

	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/webapp/webappcmd"
)

// tlsOrganization is the organization of the orchestrator's self-signed
// certificates.
const tlsOrganization = "github-runner-orchestrator"

// withTLSKeychain returns ctx with a read/write keychain filesystem for
// caching the self-signed certificate in the keychain item named by cfg,
// unless there is no such item or ctx already has one, as it does when the
// keys pre-hook has run for a configuration that names the item. This covers
// an item named only by the --tls-self-signed-keychain-item flag.
func withTLSKeychain(ctx context.Context, cfg webappcmd.ServerTLSConfig, kc ICloudKeychainConfig) (context.Context, error) {
	if cfg.SelfSignedKeychainItem == "" {
		return ctx, nil
	}
	if fs, ok := keyscmd.ReadWriteKeychainFSFromContext(ctx); ok && fs != nil {
		return ctx, nil
	}
	fs, err := newSelfSignedKeychainFS(kc)
	if err != nil {
		return ctx, err
	}
	return keyscmd.ContextWithReadWriteKeychainFS(ctx, fs), nil
}

// newServerTLSConfig returns the server *tls.Config implied by cfg for the
// specified hosts, or nil when TLS is not configured. A self-signed
// certificate named by cfg.SelfSignedKeychainItem is cached in the keychain
// (see withTLSKeychain).
func newServerTLSConfig(ctx context.Context, cfg webappcmd.ServerTLSConfig, kc ICloudKeychainConfig, hosts ...string) (*tls.Config, error) {
	ctx, err := withTLSKeychain(ctx, cfg, kc)
	if err != nil {
		return nil, err
	}
	opts := []webappcmd.ServerTLSOption{
		webappcmd.WithServerTLSHosts(hosts...),
		webappcmd.WithServerTLSOrganization(tlsOrganization),
	}
	if fs, ok := keyscmd.ReadWriteKeychainFSFromContext(ctx); ok && fs != nil {
		opts = append(opts, webappcmd.WithServerTLSKeychain(fs))
	}
	return cfg.TLSConfig(ctx, opts...)
}
