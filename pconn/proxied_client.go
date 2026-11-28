// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cloudeng.io/net/pssh"
)

// proxiedClientOptions say how runProxiedClient maintains a connection.
type proxiedClientOptions struct {
	// keepAlive is how often the connection, and its proxy host's, are
	// probed; 0 disables it.
	keepAlive time.Duration
	// forwardAgent makes the local ssh agent available to the commands that
	// are run on the connection. It is never forwarded to the proxy host.
	forwardAgent bool
	// attemptFailed reports a failed attempt to connect to the named host,
	// the connection's own or its proxy host's.
	attemptFailed func(name string) func(error, bool)
	// extra are further options for the connection, eg. its forwards.
	extra []pssh.Option
}

// runProxiedClient establishes and maintains conn, and its proxy host when it
// has one, and calls run once the client has been created. It tears both
// connections down when run returns, and reports why they stopped in order of
// precedence: the connection's own error, then its proxy host's, then a clean
// shutdown, and only then whatever run returned.
func runProxiedClient(
	ctx context.Context,
	conn ConnectionConfig,
	opts proxiedClientOptions,
	run func(runCtx context.Context, client *pssh.Client, connDone <-chan struct{}) error,
) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	psshOpts := append(identityOptions(conn, opts.forwardAgent),
		pssh.WithDialTimeout(conn.SSH.DialTimeout),
		pssh.WithKeepAlive(opts.keepAlive),
		pssh.WithOnAttemptFailed(opts.attemptFailed(conn.Name)),
	)
	psshOpts = append(psshOpts, opts.extra...)
	proxyClient, stopProxy := runProxyHost(runCtx, conn, opts.keepAlive, opts.attemptFailed)
	if proxyClient != nil {
		psshOpts = append(psshOpts, pssh.WithProxyHost(proxyClient))
	}
	client := pssh.NewClient(runCtx, "tcp", conn.HostPort(), psshOpts...)
	controller := newBackoffController(true)
	defer controller.Stop()

	// The connection is maintained for as long as run executes, and a failure
	// to connect that retrying will not fix ends it.
	var connErr error
	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		err := client.ConnectAndWait(runCtx, controller.Backoff)
		if err != nil && !isCleanShutdown(err) && !errors.Is(err, pssh.ErrClientClosed) {
			connErr = fmt.Errorf("connection %q (%s): %w", conn.Name, conn.HostPort(), err)
			cancel()
		}
	}()

	err := run(runCtx, client, connDone)
	cancel()
	client.Close()
	<-connDone
	proxyErr := stopProxy()
	switch {
	case connErr != nil:
		return connErr
	case proxyErr != nil:
		// The connection is reached through the proxy host, so a proxy host that
		// stopped is the reason this connection did, and the error it stopped
		// with says more than the ErrClientClosed that ended this one.
		return proxyErr
	case ctx.Err() != nil:
		// Shutting down because the caller asked is not a failure.
		return nil
	}
	return err
}
