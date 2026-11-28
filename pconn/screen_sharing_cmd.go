// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"cloudeng.io/cmdutil"
	"cloudeng.io/net/pssh"
)

// ScreenSharingCommand implements the 'screen-sharing' subcommand, which opens
// macOS Screen Sharing (vnc://) over a persistent SSH tunnel.
type ScreenSharingCommand struct{}

// ScreenSharingFlags defines flags for the screen-sharing subcommand.
type ScreenSharingFlags struct {
	LocalPort  int           `subcmd:"local-port,0,local port to bind on 127.0.0.1; 0 chooses a free port automatically"`
	RemoteHost string        `subcmd:"remote-host,,remote host to forward to from the SSH host; defaults to the SSH host itself"`
	RemotePort int           `subcmd:"remote-port,0,remote VNC port; 0 uses screen_sharing.remote_port or 5900"`
	KeepAlive  time.Duration `subcmd:"keep-alive,15s,'how often to probe the connection so that one that has silently failed is noticed and replaced; 0 disables'"`
	Open       bool          `subcmd:"open,true,launch Screen Sharing (vnc://) once the tunnel is connected"`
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
	return runScreenSharing(ctx, conn, sf, openScreenSharingURL)
}

func resolveScreenSharing(sf *ScreenSharingFlags, conn ConnectionConfig) (localPort int, remoteHost string, remotePort int, err error) {
	if sf.LocalPort < 0 || sf.LocalPort > 65535 {
		return 0, "", 0, fmt.Errorf("invalid --local-port %d: must be between 0 and 65535", sf.LocalPort)
	}
	if sf.RemotePort < 0 || sf.RemotePort > 65535 {
		return 0, "", 0, fmt.Errorf("invalid --remote-port %d: must be between 0 and 65535", sf.RemotePort)
	}

	localPort = sf.LocalPort
	if localPort == 0 {
		localPort = conn.SSH.ScreenSharing.LocalPort
	}
	if localPort == 0 {
		localPort, err = pickFreeLoopbackPort()
		if err != nil {
			return 0, "", 0, fmt.Errorf("choosing a local port for screen sharing: %w", err)
		}
	}

	remoteHost = strings.TrimSpace(sf.RemoteHost)
	if remoteHost == "" {
		remoteHost = strings.TrimSpace(conn.SSH.ScreenSharing.RemoteHost)
	}

	remotePort = sf.RemotePort
	if remotePort == 0 {
		remotePort = conn.SSH.ScreenSharing.RemotePort
	}
	if remotePort == 0 {
		remotePort = ScreenSharingPort
	}
	return localPort, remoteHost, remotePort, nil
}

func pickFreeLoopbackPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("unexpected listener address %T", l.Addr())
	}
	return addr.Port, nil
}

func openScreenSharingURL(ctx context.Context, vncURL string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("launching Screen Sharing is only supported on darwin; use --open=false to forward %s", vncURL)
	}
	return exec.CommandContext(ctx, "open", vncURL).Run()
}

func runScreenSharing(
	ctx context.Context,
	conn ConnectionConfig,
	sf *ScreenSharingFlags,
	openURL func(context.Context, string) error,
) error {
	localPort, remoteHost, remotePort, err := resolveScreenSharing(sf, conn)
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

	return runProxiedClient(ctx, conn, sf.KeepAlive, false, attemptFailed, extraOpts,
		func(runCtx context.Context, client *pssh.Client, connDone <-chan struct{}) error {
			if err := client.WaitConnected(runCtx); err != nil {
				return nil
			}
			vncURL := fmt.Sprintf("vnc://127.0.0.1:%d", localPort)
			status("screen sharing ready at %s", vncURL)
			if sf.Open {
				if openErr := openURL(runCtx, vncURL); openErr != nil {
					return fmt.Errorf("opening %s: %w", vncURL, openErr)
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
