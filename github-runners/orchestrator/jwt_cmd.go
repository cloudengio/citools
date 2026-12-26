// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"fmt"

	"cloudeng.io/cmdutil"
	"cloudeng.io/webapp"
	"cloudeng.io/webapp/webauth/jwtutil/jwtcmd"
)

type JWTCommand struct{}

// defaultJWTKeyID is the key ID used by jwt create when --key-id is not
// specified.
const defaultJWTKeyID = "github-orchestrator-jwt-key"

type JWTCreateFlags struct {
	jwtcmd.CreateFlags
}

// Create generates a new JWT signing key pair (ML-DSA-44 by default, or
// Ed25519). The private key is written to <filename> in JSON format and the
// public key to <filename>.pub.json; if filename is - the private key is
// written to stdout, so that it can be piped to a keychain, eg.
// cloudeng-keychain write <item> -.
func (c JWTCommand) Create(ctx context.Context, flags any, args []string) error {
	fv := flags.(*JWTCreateFlags)
	if len(args) != 1 {
		return fmt.Errorf("expected a single argument, the file to write the new key to, or - for stdout, got %d", len(args))
	}
	return jwtcmd.Create(ctx, fv.CreateFlags, args[0], jwtcmd.WithDefaultKeyID(defaultJWTKeyID))
}

type JWTIssuerFlags struct {
	jwtcmd.IssuerFlags
}

// jwtOpenBrowserFn opens the authentication URL, and is replaced by the tests.
var jwtOpenBrowserFn = webapp.OpenLink

// runJWTIssuer runs a temporary HTTPS or HTTP server that issues a JWT
// authentication cookie and redirects to the configured URL, or the web UI.
func runJWTIssuer(ctx context.Context, cfg Config, fv jwtcmd.IssuerFlags, opts ...jwtcmd.IssuerOption) error {
	if cfg.JWTIssuer == nil {
		return fmt.Errorf("jwt_issuer is not configured")
	}
	ctx, err := withTLSKeychain(ctx, cfg.JWTIssuer.TLSCerts.Merge(fv.ServerTLSFlags), cfg.ICloudKeychain)
	if err != nil {
		return err
	}
	iopts := []jwtcmd.IssuerOption{
		jwtcmd.WithDefaultSubject("orchestrator-admin"),
		jwtcmd.WithTLSOrganization(tlsOrganization),
		jwtcmd.WithOpenLink(func(u string) error { return jwtOpenBrowserFn(u) }),
	}
	if cfg.WebUI.Enabled && cfg.WebUI.ListenAddress != "" {
		iopts = append(iopts, jwtcmd.WithDefaultRedirect(jwtcmd.ServerURL(cfg.WebUI.ListenAddress, cfg.WebUI.TLSCerts.Enabled())))
	}
	return jwtcmd.RunIssuer(ctx, *cfg.JWTIssuer, fv, append(iopts, opts...)...)
}

// Issuer serves a JWT authentication cookie at a randomly generated URL,
// using the jwt_issuer configuration (Config.JWTIssuer) for everything but
// the listen address and one-shot/open-browser behaviour, which are specific
// to running this as an interactive command.
func (c JWTCommand) Issuer(ctx context.Context, flags any, _ []string) error {
	fv := flags.(*JWTIssuerFlags)
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return fmt.Errorf("no configuration loaded")
	}
	return runJWTIssuer(ctx, cfg, fv.IssuerFlags)
}
