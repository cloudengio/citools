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

	"gopkg.in/yaml.v3"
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
      screen_sharing: 15900:127.0.0.1:5900
`)
	conn := cfg.Connections[0]
	if conn.MaintainedByConnect() {
		t.Error("screen_sharing-only connection should not be maintained by connect")
	}
	lp, rh, rp := conn.SSH.screenSharing()
	if lp != 15900 || rh != "127.0.0.1" || rp != 5900 {
		t.Errorf("unexpected ScreenSharing config: got (%d, %q, %d), want (15900, %q, 5900)", lp, rh, rp, "127.0.0.1")
	}

	for _, tc := range []struct {
		name string
		spec string
		want string
	}{
		{"negative local port", "-1:5900", "local port"},
		{"oversized local port", "70000:5900", "local port"},
		{"zero remote port", "15900:0", "remote port"},
		{"negative remote port", "15900:-1", "remote port"},
		{"oversized remote port", "15900:70000", "remote port"},
		{"missing colon", "notaport", "expected <local>:<remote> or <local>:<host>:<remote>"},
		{"third port instead of host", "15900:123:5900", "third port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := parseScreenSharingSpec(tc.spec)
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
      screen_sharing: 0:127.0.0.1:%d
`, bastion.addr(), user, knownHostsPath, target.addr(), user, knownHostsPath, remoteVNC)
			} else {
				yamlSpec = fmt.Sprintf(`
connections:
  - name: mac
    host: %s
    ssh:
      user: %s
      known_hosts: [%s]
      screen_sharing: 0:%d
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
				done <- runScreenSharing(ctx, conn, nil, sf, func(_ context.Context, vncURL string) error {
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

// TestScreenSharingOpenError covers a viewer that cannot be launched, as on a
// system with nothing registered for vnc://: the tunnel works, so it is kept
// up for the viewer to be opened by hand rather than torn down.
func TestScreenSharingOpenError(t *testing.T) {
	userPriv, userSigner := newTestKey(t)
	_, targetKey := newTestKey(t)
	serveTestAgent(t, userPriv)

	const user = "testuser"
	target := newTestSSHServer(t, targetKey, userSigner, user)
	remoteVNC := echoServer(t)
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
      screen_sharing: 0:%d
`, target.addr(), user, knownHostsPath, remoteVNC))
	conn, err := cfg.Connection("mac")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	local := freePort(t)
	sf := &ScreenSharingFlags{Forward: fmt.Sprintf("%d:%d", local, remoteVNC), KeepAlive: time.Second, Open: true}
	tried := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- runScreenSharing(ctx, conn, nil, sf, func(context.Context, string) error {
			tried <- struct{}{}
			return errors.New("viewer failed")
		})
	}()

	select {
	case <-tried:
	case err := <-done:
		t.Fatalf("returned before trying the viewer: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the viewer to be tried")
	}
	// Still running, and the tunnel still carries traffic.
	echoCheck(t, local, "after-the-viewer-failed")
	select {
	case err := <-done:
		t.Fatalf("a viewer that failed ended the tunnel: %v", err)
	default:
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("got %v, want a clean shutdown", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("did not stop when cancelled")
	}
}

// TestScreenSharingEmptyBlock covers screen_sharing: "", which opts in with
// the defaults: the connection is for screen sharing and not one for 'pconn
// connect' to maintain.
func TestScreenSharingEmptyBlock(t *testing.T) {
	cfg := parseConfig(t, `
connections:
  - name: mac
    host: mac.example.com
    ssh:
      screen_sharing: ""
  # No screen_sharing setting at all, which screen sharing works for too.
  - name: plain
    host: plain.example.com
    type: ssh
`)
	mac, plain := cfg.Connections[0], cfg.Connections[1]
	if mac.MaintainedByConnect() {
		t.Error("a connection with an empty screen_sharing setting is for screen sharing, not for connect")
	}
	if !plain.MaintainedByConnect() {
		t.Error("a connection with no blocks at all is still maintained by connect")
	}
	// Without a screen_sharing setting the defaults apply rather than a nil pointer being dereferenced.
	_, host, port, err := resolveScreenSharing(&ScreenSharingFlags{Forward: "15901:5900"}, plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" || port != ScreenSharingPort {
		t.Errorf("got %q:%d, want the connection's own host on %d", host, port, ScreenSharingPort)
	}
}

// TestPickFreeLoopbackPort covers choosing a local port: one above 5900 and
// well below the ephemeral range, that nothing is listening on and that no
// connection is configured to bind.
func TestPickFreeLoopbackPort(t *testing.T) {
	port, err := pickFreeLoopbackPort(nil)
	if err != nil {
		t.Fatal(err)
	}
	if port < firstScreenSharingPort || port > lastScreenSharingPort {
		t.Errorf("got %d, want a port from %d to %d", port, firstScreenSharingPort, lastScreenSharingPort)
	}

	// A port that a connection is configured to bind is skipped, and so is one
	// that something is already listening on.
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	taken := func(p int) bool { return p == port+1 }
	next, err := pickFreeLoopbackPort(taken)
	if err != nil {
		t.Fatal(err)
	}
	if next == port || next == port+1 {
		t.Errorf("got %d, want neither %d, which is listened on, nor %d, which is configured", next, port, port+1)
	}

	// With every port taken, the error says how to choose one instead.
	if _, err := pickFreeLoopbackPort(func(int) bool { return true }); err == nil ||
		!strings.Contains(err.Error(), "screen_sharing") {
		t.Errorf("got %v, want an error saying how to choose a port", err)
	}
}

// TestScreenSharingPortConflicts covers the screen sharing port in pconn's
// bookkeeping of local ports: it is a port that the connection binds, so it
// must not clash with any other, and nothing else may be given it.
func TestScreenSharingPortConflicts(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec string
		want string
	}{
		{
			name: "one of its own forwards",
			spec: `
connections:
  - name: mac
    host: mac.example.com
    ssh:
      port_forward:
        forwards: [5901:80]
      screen_sharing: 5901:5900
`,
			want: "screen_sharing local port 5901 is also one of its forwards",
		},
		{
			name: "another connection's forward, in a group of its own",
			spec: `
connections:
  - name: web
    host: web.example.com
    ssh:
      port_forward:
        groups: [web]
        forwards: [5901:80]
  - name: mac
    host: mac.example.com
    ssh:
      screen_sharing: 5901:5900
`,
			want: `the screen_sharing local port of connection "mac" is also bound by connection "web"`,
		},
		{
			name: "another connection's screen sharing",
			spec: `
connections:
  - name: mac
    host: mac.example.com
    ssh:
      screen_sharing: 5901:5900
  - name: studio
    host: studio.example.com
    ssh:
      screen_sharing: 5901:5900
`,
			want: "conflict on local port 5901",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tc.spec), &cfg); err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}

	// Anything else that binds a local port, such as the page that 'pconn
	// serve' serves, sees the screen sharing port as taken.
	cfg := parseConfig(t, `
connections:
  - name: mac
    host: mac.example.com
    ssh:
      screen_sharing: 8099:5900
`)
	if name, ok := cfg.ForwardsLocalPort(8099); !ok || name != "mac" {
		t.Errorf("got %q %v, want the screen sharing port reported as bound by mac", name, ok)
	}
}
