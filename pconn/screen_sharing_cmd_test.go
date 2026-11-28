// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBrowseURLVNC(t *testing.T) {
	f := ForwardConfig{Forward: "15900:5900", URL: "vnc"}
	if err := f.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	got, ok := f.BrowseURL()
	if !ok || got != "vnc://127.0.0.1:15900" {
		t.Errorf("BrowseURL = (%q, %v), want (%q, true)", got, ok, "vnc://127.0.0.1:15900")
	}
}

func TestScreenSharingConfigValidation(t *testing.T) {
	cfg := parseConfig(t, `
connections:
  - name: mac-studio
    host: mac-studio.internal
    ssh:
      screen_sharing:
        local_port: 15900
        remote_host: 127.0.0.1
        remote_port: 5900
`)
	conn := cfg.Connections[0]
	if conn.MaintainedByConnect() {
		t.Error("screen_sharing-only connection should not be maintained by connect")
	}
	if conn.SSH.ScreenSharing.LocalPort != 15900 || conn.SSH.ScreenSharing.RemotePort != 5900 {
		t.Errorf("unexpected ScreenSharing config: %+v", conn.SSH.ScreenSharing)
	}

	for _, tc := range []struct {
		name string
		sc   ScreenSharingConfig
		want string
	}{
		{"negative local port", ScreenSharingConfig{LocalPort: -1}, "local_port"},
		{"oversized local port", ScreenSharingConfig{LocalPort: 70000}, "local_port"},
		{"negative remote port", ScreenSharingConfig{RemotePort: -1}, "remote_port"},
		{"blank remote host", ScreenSharingConfig{RemoteHost: "   "}, "remote_host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.sc.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestScreenSharingDirectAndProxyIntegration(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proxy bool
	}{
		{name: "direct", proxy: false},
		{name: "via proxy", proxy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userPriv, userSigner := newTestKey(t)
			_, bastionKey := newTestKey(t)
			_, targetKey := newTestKey(t)
			serveTestAgent(t, userPriv)

			const user = "testuser"
			target := newTestSSHServer(t, targetKey, userSigner, user)
			remoteVNC := echoServer(t)

			knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
			knownHosts := knownHostsLine(target, targetKey.PublicKey())

			var bastion *testSSHServer
			var yamlSpec string
			if tc.proxy {
				bastion = newTestSSHServer(t, bastionKey, userSigner, user)
				knownHosts += knownHostsLine(bastion, bastionKey.PublicKey())
				yamlSpec = fmt.Sprintf(`
connections:
  - name: bastion
    host: %s
    ssh:
      user: %s
      known_hosts: [%s]
  - name: mac
    host: %s
    ssh:
      user: %s
      known_hosts: [%s]
      proxy: bastion
      screen_sharing:
        remote_host: 127.0.0.1
        remote_port: %d
`, bastion.addr(), user, knownHostsPath, target.addr(), user, knownHostsPath, remoteVNC)
			} else {
				yamlSpec = fmt.Sprintf(`
connections:
  - name: mac
    host: %s
    ssh:
      user: %s
      known_hosts: [%s]
      screen_sharing:
        remote_port: %d
`, target.addr(), user, knownHostsPath, remoteVNC)
			}
			if err := os.WriteFile(knownHostsPath, []byte(knownHosts), 0600); err != nil {
				t.Fatal(err)
			}

			cfg := parseConfig(t, yamlSpec)
			conn, err := cfg.Connection("mac")
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			openedCh := make(chan string, 1)
			sf := &ScreenSharingFlags{KeepAlive: time.Second, Open: true}
			done := make(chan error, 1)
			go func() {
				done <- runScreenSharing(ctx, conn, sf, func(_ context.Context, vncURL string) error {
					openedCh <- vncURL
					return nil
				})
			}()

			var vncURL string
			select {
			case err := <-done:
				t.Fatalf("runScreenSharing exited early: %v", err)
			case vncURL = <-openedCh:
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for screen sharing url")
			}

			u, err := url.Parse(vncURL)
			if err != nil {
				t.Fatalf("parse url %q: %v", vncURL, err)
			}
			if u.Scheme != "vnc" || u.Hostname() != "127.0.0.1" {
				t.Fatalf("unexpected vnc URL %q", vncURL)
			}
			_, portStr, err := net.SplitHostPort(u.Host)
			if err != nil {
				t.Fatalf("split host port %q: %v", u.Host, err)
			}
			localPort, err := strconv.Atoi(portStr)
			if err != nil || localPort <= 0 {
				t.Fatalf("unexpected local port in %q", vncURL)
			}

			echoCheck(t, localPort, "vnc-handshake")
			if bastion != nil && bastion.connCount() != 1 {
				t.Errorf("bastion connCount = %d, want 1", bastion.connCount())
			}
			if target.connCount() != 1 {
				t.Errorf("target connCount = %d, want 1", target.connCount())
			}

			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("runScreenSharing returned error on cancel: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for screen sharing shutdown")
			}
		})
	}
}

func TestScreenSharingOpenError(t *testing.T) {
	userPriv, userSigner := newTestKey(t)
	_, targetKey := newTestKey(t)
	serveTestAgent(t, userPriv)

	const user = "testuser"
	target := newTestSSHServer(t, targetKey, userSigner, user)
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(knownHostsPath, []byte(knownHostsLine(target, targetKey.PublicKey())), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := parseConfig(t, fmt.Sprintf(`
connections:
  - name: mac
    host: %s
    ssh:
      user: %s
      known_hosts: [%s]
`, target.addr(), user, knownHostsPath))
	conn, err := cfg.Connection("mac")
	if err != nil {
		t.Fatal(err)
	}

	sf := &ScreenSharingFlags{KeepAlive: time.Second, Open: true}
	err = runScreenSharing(t.Context(), conn, sf, func(context.Context, string) error {
		return errors.New("viewer failed")
	})
	if err == nil || !strings.Contains(err.Error(), "viewer failed") {
		t.Errorf("got %v, want viewer error", err)
	}
}
