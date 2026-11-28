// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"cloudeng.io/cmdutil"
	"cloudeng.io/net/pssh"
	"cloudeng.io/webapp"
)

// ScreenSharingCommand implements the 'screen-sharing' subcommand, which opens
// macOS Screen Sharing (vnc://) over a persistent SSH tunnel.
type ScreenSharingCommand struct{}

// ScreenSharingFlags defines flags for the screen-sharing subcommand.
type ScreenSharingFlags struct {
	Forward   string        `subcmd:"forward,,'<local-port>:<remote-port> or <local-port>:<host>:<remote-port> forward to use instead of screen_sharing in config (local-port 0 chooses a free port; defaults to 0:5900)'"`
	KeepAlive time.Duration `subcmd:"keep-alive,15s,'how often to probe the connection so that one that has silently failed is noticed and replaced; 0 disables'"`
	Open      bool          `subcmd:"open,true,'launch the vnc:// viewer, macOS Screen Sharing, once the tunnel is connected; if it cannot be launched the tunnel stays up and its address is printed'"`
}

// Run executes the screen-sharing command.
func (c ScreenSharingCommand) Run(ctx context.Context, flags any, args []string) error {
	sf := flags.(*ScreenSharingFlags)
	if len(args) != 1 {
		return fmt.Errorf("exactly one connection must be named, got %d", len(args))
	}
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return fmt.Errorf("no configuration found in context")
	}
	conn, err := cfg.Connection(args[0])
	if err != nil {
		return err
	}
	// A port that some connection is configured to bind is not one to choose,
	// since that connection could then not bind it.
	taken := func(port int) bool {
		_, ok := cfg.ForwardsLocalPort(port)
		return ok
	}
	return runScreenSharing(ctx, conn, taken, sf, openScreenSharingURL)
}

// resolveScreenSharing works out the ports and host of the forward from --forward
// if set, otherwise from the connection's screen_sharing setting, or defaults.
// taken reports the ports that a local port is not to be chosen from, and may be nil.
func resolveScreenSharing(sf *ScreenSharingFlags, conn ConnectionConfig, taken func(int) bool) (localPort int, remoteHost string, remotePort int, err error) {
	if strings.TrimSpace(sf.Forward) != "" {
		localPort, remoteHost, remotePort, err = parseScreenSharingSpec(sf.Forward)
		if err != nil {
			return 0, "", 0, fmt.Errorf("invalid --forward %q: %w", sf.Forward, err)
		}
	} else {
		localPort, remoteHost, remotePort = conn.SSH.screenSharing()
	}
	if localPort == 0 {
		localPort, err = pickFreeLoopbackPort(taken)
		if err != nil {
			return 0, "", 0, fmt.Errorf("choosing a local port for screen sharing: %w", err)
		}
	}
	return localPort, remoteHost, remotePort, nil
}

// The ports that a local port for screen sharing is chosen from: above that of
// the local Screen Sharing server, 5900, and well below the ephemeral range,
// 49152 and up on macOS, from which the system assigns the local ports of
// outgoing connections. A port is chosen once and bound again on every
// reconnection, and one from the ephemeral range could by then be in use.
const (
	firstScreenSharingPort = ScreenSharingPort + 1
	lastScreenSharingPort  = ScreenSharingPort + 99
)

// pickFreeLoopbackPort returns a port that can be bound on 127.0.0.1, from
// the range above and skipping those that taken reports, which may be nil.
func pickFreeLoopbackPort(taken func(int) bool) (int, error) {
	for port := firstScreenSharingPort; port <= lastScreenSharingPort; port++ {
		if taken != nil && taken(port) {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		_ = l.Close()
		return port, nil
	}
	return 0, fmt.Errorf("no free port between %d and %d: configure screen_sharing or use --forward", firstScreenSharingPort, lastScreenSharingPort)
}

// openScreenSharingURL opens the vnc:// url with the system's viewer for it,
// which on macOS is Screen Sharing.
func openScreenSharingURL(_ context.Context, vncURL string) error {
	return webapp.OpenLinkWithSchemes(vncURL, "vnc")
}

// runScreenSharing maintains the forward to the connection's VNC server until
// ctx is done, opening it with openURL once it is up. taken reports the ports
// that are not to be chosen as its local port, and may be nil.
func runScreenSharing(
	ctx context.Context,
	conn ConnectionConfig,
	taken func(int) bool,
	sf *ScreenSharingFlags,
	openURL func(context.Context, string) error,
) error {
	localPort, remoteHost, remotePort, err := resolveScreenSharing(sf, conn, taken)
	if err != nil {
		return err
	}

	status := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "pconn: "+format+"\n", args...)
	}
	attemptFailed := func(name string) func(error, bool) {
		return func(err error, _ bool) {
			status("connecting to %s failed: %v", name, err)
		}
	}
	if hop, ok := conn.ProxyHost(); ok {
		status("reaching %s through %s", conn.Name, hop.Name)
	}

	var extraOpts []pssh.Option
	if remoteHost != "" {
		extraOpts = append(extraOpts, pssh.WithLocalPortForwardTo(localPort, remoteHost, remotePort))
	} else {
		extraOpts = append(extraOpts, pssh.WithLocalPortForward(localPort, remotePort))
	}

	opts := proxiedClientOptions{
		keepAlive:     sf.KeepAlive,
		attemptFailed: attemptFailed,
		extra:         extraOpts,
	}
	return runProxiedClient(ctx, conn, opts,
		func(runCtx context.Context, client *pssh.Client, connDone <-chan struct{}) error {
			if err := client.WaitConnected(runCtx); err != nil {
				// Either ctx is done or the connection failed for good, and
				// runProxiedClient reports the connection's own error in
				// preference to this one, so there is nothing to add here.
				return nil
			}
			vncURL := fmt.Sprintf("vnc://127.0.0.1:%d", localPort)
			status("screen sharing ready at %s", vncURL)
			if sf.Open {
				// Not a reason to give up a tunnel that works: the viewer can
				// be opened by hand at the address above.
				if openErr := openURL(runCtx, vncURL); openErr != nil {
					status("could not open %s: %v; the tunnel is up, so open it yourself", vncURL, openErr)
				}
			}
			select {
			case <-runCtx.Done():
			case <-connDone:
			}
			return nil
		},
	)
}
