// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"cmp"
	"context"
	"crypto/tls"

	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/file"
	"cloudeng.io/file/localfs"
	"cloudeng.io/webapp"
)

// TLSCertFlags are the CLI flags for configuring TLS certificates and policy,
// defaulting tls-policy to strict.
type TLSCertFlags struct {
	CertFile               string                        `subcmd:"tls-cert,,tls certificate file"`
	KeyFile                string                        `subcmd:"tls-key,,tls private key file"`
	TLSPolicy              webapp.TLSPolicy              `subcmd:"tls-policy,strict,'tls policy, one of transitional or strict, strict requires post-quantum or P-384 key exchange'"`
	SelfSignedTLS          bool                          `subcmd:"tls-self-signed,false,serve HTTPS using a self-signed certificate"`
	SelfSignedKeychainItem string                        `subcmd:"tls-self-signed-keychain-item,,macOS keychain item name to cache the self-signed certificate"`
	SelfSignedAlgorithm    webapp.SelfSignedKeyAlgorithm `subcmd:"tls-self-signed-algorithm,,'key algorithm for self-signed TLS certificates (ecdsa-p256, ecdsa-p384, ed25519, rsa-2048, rsa-4096, mldsa44, mldsa65, mldsa87; defaults to mldsa65)'"`
}

// mergeTLSCertConfig returns cfg with non-empty fields from flags applied.
// Because TLSCertFlags defaults TLSPolicy to strict, transitional in flags
// overrides cfg and strict/empty in flags fills an unset policy in cfg.
func mergeTLSCertConfig(cfg TLSCertConfig, flags TLSCertFlags) TLSCertConfig {
	if flags.CertFile != "" {
		cfg.CertFile = flags.CertFile
	}
	if flags.KeyFile != "" {
		cfg.KeyFile = flags.KeyFile
	}
	if flags.TLSPolicy == webapp.TLSPolicyTransitional || cfg.TLSPolicy == "" {
		cfg.TLSPolicy = flags.TLSPolicy
	}
	if flags.SelfSignedTLS {
		cfg.SelfSigned = true
	}
	if flags.SelfSignedKeychainItem != "" {
		cfg.SelfSignedKeychainItem = flags.SelfSignedKeychainItem
	}
	if flags.SelfSignedAlgorithm != "" {
		cfg.SelfSignedAlgorithm = flags.SelfSignedAlgorithm
	}
	return cfg
}

// newServerTLSConfig builds a server *tls.Config from cfg using either
// cert_file/key_file or, when self-signed TLS is enabled,
// webapp.TLSConfigUsingSelfSignedCert (defaulting SelfSignedAlgorithm to
// webapp.SelfSignedKeyMLDSA65). When cfg.SelfSignedKeychainItem is set, the
// certificate is cached in the macOS keychain using kc (or any
// file.ReadWriteFileFS in ctx for testing). Returns (nil, nil) when TLS is not
// configured.
func newServerTLSConfig(ctx context.Context, cfg TLSCertConfig, kc ICloudKeychainConfig, hosts ...string) (*tls.Config, error) {
	if cfg.TLSPolicy == "" {
		cfg.TLSPolicy = webapp.TLSPolicyStrict
	}
	if err := validateTLSCerts("", cfg); err != nil {
		return nil, err
	}
	hasFiles := cfg.CertFile != "" || cfg.KeyFile != ""
	useSelfSigned := cfg.SelfSigned || cfg.SelfSignedCache != "" || cfg.SelfSignedKeychainItem != ""
	var tlsCfg *tls.Config
	var err error
	switch {
	case hasFiles:
		tlsCfg, err = cfg.TLSConfig()
		if err != nil {
			return nil, err
		}
	case useSelfSigned:
		var store file.ReadWriteFileFS
		cacheName := cfg.SelfSignedCache
		if cfg.SelfSignedKeychainItem != "" {
			cacheName = cfg.SelfSignedKeychainItem
			if s, ok := keyscmd.ReadWriteKeychainFSFromContext(ctx); ok && s != nil {
				store = s
			} else {
				store, err = newSelfSignedKeychainFS(kc)
				if err != nil {
					return nil, err
				}
			}
		} else if cacheName != "" {
			if s, ok := file.ReadWriteFileFSFromContext(ctx); ok && s != nil {
				store = s
			} else {
				store = localfs.New(localfs.WithFileLocking())
			}
		}
		alg := cmp.Or(cfg.SelfSignedAlgorithm, webapp.SelfSignedKeyMLDSA65)
		tlsCfg, err = webapp.TLSConfigUsingSelfSignedCert(
			ctx,
			store,
			cacheName,
			webapp.WithSelfSignedHosts(hosts...),
			webapp.WithSelfSignedOrganizations("github-runner-orchestrator"),
			webapp.WithSelfSignedKeyAlgorithm(alg),
			webapp.WithSelfSignedTLSPolicy(cfg.TLSPolicy),
		)
		if err != nil {
			return nil, err
		}
	default:
		return nil, nil
	}
	webapp.LogNonStrictClients(ctx, tlsCfg)
	return tlsCfg, nil
}
