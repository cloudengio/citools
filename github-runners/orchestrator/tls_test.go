// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/webapp"
)

type memKeychainFS struct {
	mu    sync.Mutex
	items map[string][]byte
}

func newMemKeychainFS() *memKeychainFS {
	return &memKeychainFS{items: make(map[string][]byte)}
}

func (m *memKeychainFS) ReadFile(name string) ([]byte, error) {
	return m.ReadFileCtx(context.Background(), name)
}

func (m *memKeychainFS) ReadFileCtx(_ context.Context, name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.items[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return bytes.Clone(data), nil
}

func (m *memKeychainFS) WriteFile(name string, data []byte, mode fs.FileMode) error {
	return m.WriteFileCtx(context.Background(), name, data, mode)
}

func (m *memKeychainFS) WriteFileCtx(_ context.Context, name string, data []byte, _ fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[name] = bytes.Clone(data)
	return nil
}

func TestTLSCertConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     TLSCertConfig
		wantErr string
	}{
		{"empty", TLSCertConfig{}, ""},
		{"self_signed", TLSCertConfig{SelfSigned: true}, ""},
		{"self_signed_cache", TLSCertConfig{SelfSignedCache: "/tmp/cert.pem"}, ""},
		{"self_signed_keychain", TLSCertConfig{SelfSignedKeychainItem: "orch-webui-tls"}, ""},
		{"cert_without_key", TLSCertConfig{TLSCertConfig: webapp.TLSCertConfig{CertFile: "c.pem"}}, "cert_file and key_file must both be specified"},
		{"self_signed_and_cert", TLSCertConfig{SelfSigned: true, TLSCertConfig: webapp.TLSCertConfig{CertFile: "c.pem", KeyFile: "k.pem"}}, "self_signed cannot be combined"},
		{"cache_and_keychain", TLSCertConfig{SelfSignedCache: "/tmp/c.pem", SelfSignedKeychainItem: "item"}, "cannot both be specified"},
	} {
		err := validateTLSCerts("web_ui.tls_certs.", tc.cfg)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestMergeTLSCertConfig(t *testing.T) {
	merged := mergeTLSCertConfig(
		TLSCertConfig{SelfSignedKeychainItem: "from-cfg"},
		TLSCertFlags{
			TLSPolicy:           webapp.TLSPolicyTransitional,
			SelfSignedTLS:       true,
			SelfSignedAlgorithm: webapp.SelfSignedKeyECDSAP256,
		},
	)
	if merged.SelfSignedKeychainItem != "from-cfg" {
		t.Errorf("got keychain item %q, want from-cfg", merged.SelfSignedKeychainItem)
	}
	if merged.TLSPolicy != webapp.TLSPolicyTransitional {
		t.Errorf("got policy %q, want transitional", merged.TLSPolicy)
	}
	if !merged.SelfSigned {
		t.Error("expected SelfSigned true")
	}
	if merged.SelfSignedAlgorithm != webapp.SelfSignedKeyECDSAP256 {
		t.Errorf("got alg %q, want ecdsa-p256", merged.SelfSignedAlgorithm)
	}
}

func TestNewServerTLSConfig(t *testing.T) {
	ctx := context.Background()

	// Unconfigured returns (nil, nil).
	tlsCfg, err := newServerTLSConfig(ctx, TLSCertConfig{}, ICloudKeychainConfig{})
	if err != nil || tlsCfg != nil {
		t.Fatalf("unconfigured: got (%v, %v), want (nil, nil)", tlsCfg, err)
	}

	// Self-signed in memory defaults to ML-DSA-65.
	tlsCfg, err = newServerTLSConfig(ctx, TLSCertConfig{SelfSigned: true}, ICloudKeychainConfig{}, "127.0.0.1")
	if err != nil {
		t.Fatalf("self-signed in memory: %v", err)
	}
	leaf, err := x509.ParseCertificate(tlsCfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.SignatureAlgorithm != x509.MLDSA65 {
		t.Errorf("default self-signed alg = %v, want MLDSA65", leaf.SignatureAlgorithm)
	}

	// File-based cache creates on first call and reuses on second call.
	cacheFile := filepath.Join(t.TempDir(), "webui.pem")
	fileCfg := TLSCertConfig{SelfSignedCache: cacheFile}
	first, err := newServerTLSConfig(ctx, fileCfg, ICloudKeychainConfig{})
	if err != nil {
		t.Fatalf("file cache first: %v", err)
	}
	second, err := newServerTLSConfig(ctx, fileCfg, ICloudKeychainConfig{})
	if err != nil {
		t.Fatalf("file cache second: %v", err)
	}
	if !bytes.Equal(first.Certificates[0].Certificate[0], second.Certificates[0].Certificate[0]) {
		t.Error("expected file cache to reuse certificate")
	}

	// Keychain item creates when missing, reuses when valid, and updates when
	// algorithm changes.
	memFS := newMemKeychainFS()
	kctx := keyscmd.ContextWithReadWriteKeychainFS(ctx, memFS)
	kcCfg := TLSCertConfig{SelfSignedKeychainItem: "orch-webui-tls"}
	kcFirst, err := newServerTLSConfig(kctx, kcCfg, ICloudKeychainConfig{})
	if err != nil {
		t.Fatalf("keychain first: %v", err)
	}
	if _, ok := memFS.items["orch-webui-tls"]; !ok {
		t.Fatal("expected keychain item to be created when missing")
	}
	kcSecond, err := newServerTLSConfig(kctx, kcCfg, ICloudKeychainConfig{})
	if err != nil {
		t.Fatalf("keychain second: %v", err)
	}
	if !bytes.Equal(kcFirst.Certificates[0].Certificate[0], kcSecond.Certificates[0].Certificate[0]) {
		t.Error("expected keychain item to be reused on second call")
	}
	kcUpdatedCfg := TLSCertConfig{
		SelfSignedKeychainItem: "orch-webui-tls",
		SelfSignedAlgorithm:    webapp.SelfSignedKeyECDSAP256,
	}
	kcUpdated, err := newServerTLSConfig(kctx, kcUpdatedCfg, ICloudKeychainConfig{})
	if err != nil {
		t.Fatalf("keychain algorithm update: %v", err)
	}
	if bytes.Equal(kcFirst.Certificates[0].Certificate[0], kcUpdated.Certificates[0].Certificate[0]) {
		t.Error("expected keychain item to be updated when algorithm changed")
	}
}
