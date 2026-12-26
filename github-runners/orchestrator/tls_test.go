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
	"sync"
	"testing"

	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/webapp"
	"cloudeng.io/webapp/webappcmd"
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

func TestNewServerTLSConfig(t *testing.T) {
	ctx := context.Background()

	// Unconfigured returns (nil, nil).
	tlsCfg, err := newServerTLSConfig(ctx, webappcmd.ServerTLSConfig{}, ICloudKeychainConfig{})
	if err != nil || tlsCfg != nil {
		t.Fatalf("unconfigured: got (%v, %v), want (nil, nil)", tlsCfg, err)
	}

	// Self-signed in memory defaults to ML-DSA-65.
	tlsCfg, err = newServerTLSConfig(ctx, webappcmd.ServerTLSConfig{SelfSigned: true}, ICloudKeychainConfig{}, "127.0.0.1")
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
	fileCfg := webappcmd.ServerTLSConfig{SelfSignedCache: cacheFile}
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
	kcCfg := webappcmd.ServerTLSConfig{SelfSignedKeychainItem: "orch-webui-tls"}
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
	kcUpdatedCfg := webappcmd.ServerTLSConfig{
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
