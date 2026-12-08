// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"cloudeng.io/cmdutil"
	"cloudeng.io/cmdutil/keys"
	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/file/localfs"
	"cloudeng.io/webapp"
	"cloudeng.io/webapp/webauth/jwtutil"
)

type JWTCommand struct{}

type JWTCreateFlags struct {
	KeyID     string `subcmd:"key-id,github-orchestrator-jwt-key,key ID for the signing key pair"`
	KeyUser   string `subcmd:"key-user,,user associated with the key pair"`
	Algorithm string `subcmd:"algorithm,ed25519,'signing algorithm for the key pair: ed25519 or mldsa44'"`
	Update    bool   `subcmd:"update,false,overwrite the destination file if it already exists"`
}

// Create generates a new JWT signing key pair (Ed25519 by default, or ML-DSA),
// if a filename is specified the private key is written to <filename> in json
// format and the public key to <filename>.pub.json. If filename is - for stdout
// then the public key is written to keyuser-keyid.pub.json.
func (c JWTCommand) Create(ctx context.Context, flags any, args []string) error {
	fv := flags.(*JWTCreateFlags)
	if fv.KeyID == "" {
		return fmt.Errorf("key ID is required")
	}
	if fv.KeyUser == "" {
		return fmt.Errorf("key user is required")
	}
	if len(args) != 1 {
		return fmt.Errorf("expected a single argument, the file to write the new key to, got %d", len(args))
	}
	filename := args[0]

	if !keyscmd.IsStdoutStdin(filename) {
		if err := keyscmd.IsDstSafe(filename); err != nil {
			return err
		}
		if ext := filepath.Ext(filename); ext != ".json" {
			return fmt.Errorf("expected a .json file, got %q with extension %q", filename, ext)
		}
		if !fv.Update {
			if _, err := localfs.New().Stat(ctx, filename); err == nil {
				return fmt.Errorf("%q already exists, use --update to overwrite it", filename)
			} else if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("failed to check for an existing %q: %w", filename, err)
			}
		}
	}

	info, algName, err := newSigningKeyInfo(fv.KeyUser, fv.KeyID, fv.Algorithm)
	if err != nil {
		return err
	}

	err = keyscmd.SafeWriteKeyInfoJSON(ctx, info, args[0], 0600)
	if err != nil {
		return fmt.Errorf("failed to safely write the new key to %q: %w", args[0], err)
	}

	pkFilename := strings.TrimSuffix(filename, ".json") + ".pub.json"
	if keyscmd.IsStdoutStdin(filename) {
		pkFilename = info.User + "-" + info.ID + ".pub.json"
	}

	pk := jwtutil.CloneKeyInfoForPublicKey(info)
	out, err := json.Marshal(pk)
	if err != nil {
		return fmt.Errorf("failed to marshal the public key: %w", err)
	}
	dst := localfs.New()
	if err := dst.WriteFile(pkFilename, out, 0600); err != nil {
		return fmt.Errorf("failed to write the public key to %q: %w", pkFilename, err)
	}

	o := os.Stdout
	if keyscmd.IsStdoutStdin(filename) {
		filename = "stdout"
		o = os.Stderr
	}

	fmt.Fprintf(o, "Created %s JWT signing key pair:\n", algName) //nolint:errcheck
	fmt.Fprintf(o, "             file: %s\n", filename)            //nolint:errcheck
	fmt.Fprintf(o, "  public key file: %s\n", pkFilename)     //nolint:errcheck
	fmt.Fprintf(o, "           key ID: %s\n", fv.KeyID)       //nolint:errcheck
	fmt.Fprintf(o, "             user: %s\n", fv.KeyUser)     //nolint:errcheck

	return nil
}

func newSigningKeyInfo(user, id, algorithm string) (keys.Info, string, error) {
	switch strings.ToLower(strings.TrimSpace(algorithm)) {
	case "", "ed25519", "eddsa":
		info, err := jwtutil.NewED25519KeyInfo(user, id)
		return info, "Ed25519", err
	case "mldsa44", "ml-dsa-44":
		info, err := jwtutil.NewMLDSAKeyInfo(user, id, mldsa.MLDSA44())
		return info, "ML-DSA-44", err
	default:
		return keys.Info{}, "", fmt.Errorf("unsupported signing algorithm %q: must be one of ed25519 or mldsa44", algorithm)
	}
}

type JWTIssuerFlags struct {
	Address       string `subcmd:"address,127.0.0.1:0,'listen address for the authentication server (defaults to 127.0.0.1 on an ephemeral port)'"`
	OneShot       bool   `subcmd:"one-shot,false,shut down the server after serving the first authentication request"`
	OpenBrowser   bool   `subcmd:"open-browser,true,automatically open the authentication URL in the default browser"`
	FixedURLPath  string `subcmd:"fixed-url-path,,'fixed URL path for the authentication server (overrides the random path)'"`
	IssueRedirect bool   `subcmd:"issue-redirect,true,automatically issue a redirect after setting the authentication cookie"`
	TLSCertFlags
}

// jwtOpenBrowserFn opens the authentication URL, and is replaced by the tests.
var jwtOpenBrowserFn = webapp.OpenLink

// runJWTIssuer runs a temporary HTTP server that issues a single JWT
// authentication cookie and redirects to the configured URL.
func runJWTIssuer(ctx context.Context, cfg Config, fv *JWTIssuerFlags) error {
	if fv.Address == "" {
		fv.Address = "127.0.0.1:0"
	}
	if err := validateListenAddress(fv.Address); err != nil {
		return err
	}

	if cfg.JWTIssuer == nil {
		return fmt.Errorf("jwt_issuer is not configured")
	}
	jwtCfg := cfg.JWTIssuer
	if err := jwtCfg.Validate(); err != nil {
		return fmt.Errorf("invalid jwt_issuer configuration: %w", err)
	}

	spec := jwtCfg.SigningKey
	signer, err := jwtutil.SignerForKey(ctx, spec)
	if err != nil {
		return fmt.Errorf("failed to load JWT signing key %v: %w", spec, err)
	}

	subject := jwtCfg.Subject
	if subject == "" {
		if spec.User != "" {
			subject = spec.User
		} else {
			subject = "orchestrator-admin"
		}
	}

	redirectURL := jwtCfg.Redirect
	if redirectURL == "" && cfg.WebUI.Enabled && cfg.WebUI.ListenAddress != "" {
		redirectURL = formatWebURL(cfg.WebUI.ListenAddress, cfg.WebUI.TLSCerts.Enabled())
	}

	issuerOpts := append(jwtCfg.IssuerOptions(false), jwtutil.WithSubject(subject))
	if fv.IssueRedirect && redirectURL != "" {
		issuerOpts = append(issuerOpts, jwtutil.WithRedirect(redirectURL))
	}

	issuer, err := jwtutil.NewJWTIssuer(signer, issuerOpts...)
	if err != nil {
		return fmt.Errorf("failed to create JWT issuer: %w", err)
	}
	warnCookieSize(ctx, signer, issuerOpts)

	randBytes := make([]byte, 16)
	if _, err := rand.Read(randBytes); err != nil {
		return fmt.Errorf("failed to generate random token: %w", err)
	}
	randomHex := hex.EncodeToString(randBytes)
	authPath := "/auth/" + randomHex
	if fv.FixedURLPath != "" {
		authPath = fv.FixedURLPath
	}

	mux := http.NewServeMux()
	doneCh := make(chan struct{})
	var shutdownOnce sync.Once

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != authPath && r.URL.Path != authPath+"/" {
			http.NotFound(w, r)
			return
		}
		issuer.ServeHTTP(w, r)
		if fv.OneShot {
			shutdownOnce.Do(func() {
				close(doneCh)
			})
		}
	})

	ln, err := net.Listen("tcp", fv.Address)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", fv.Address, err)
	}
	defer func() { _ = ln.Close() }()

	actualAddr := ln.Addr().String()
	host, _, err := net.SplitHostPort(actualAddr)
	if err != nil {
		return fmt.Errorf("failed to determine host of %s: %w", actualAddr, err)
	}
	tlsCerts := mergeTLSCertConfig(jwtCfg.TLSCerts, fv.TLSCertFlags)
	tlsCfg, err := newServerTLSConfig(ctx, tlsCerts, cfg.ICloudKeychain, host)
	if err != nil {
		return err
	}

	scheme := "http"
	if tlsCfg != nil {
		scheme = "https"
	}
	authURL := fmt.Sprintf("%s://%s%s", scheme, actualAddr, authPath)
	fmt.Printf("\nAuthentication URL (visit in browser to set JWT cookie):\n  %s\n\n", authURL)
	if redirectURL != "" && fv.IssueRedirect {
		fmt.Printf("After setting the cookie, you will be redirected to:\n  %s\n\n", redirectURL)
	}

	if fv.OpenBrowser {
		_ = jwtOpenBrowserFn(authURL)
	}

	server := &http.Server{
		Handler:           mux,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		var serveErr error
		if tlsCfg != nil {
			serveErr = server.ServeTLS(ln, "", "")
		} else {
			serveErr = server.Serve(ln)
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		return ctx.Err()
	case err := <-errCh:
		return err
	case <-doneCh:
		time.Sleep(100 * time.Millisecond)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		fmt.Println("Authentication cookie issued. Server stopped.")
		return nil
	}
}

// Issuer serves a single JWT authentication cookie at a randomly generated
// URL, using the jwt_issuer configuration (Config.JWTIssuer) for everything
// but the listen address, subject and one-shot/open-browser behaviour, which
// are specific to running this as an interactive, one-off command.
func (c JWTCommand) Issuer(ctx context.Context, flags any, _ []string) error {
	fv := flags.(*JWTIssuerFlags)
	cfg, ok := cmdutil.ContextValue[Config](ctx)
	if !ok {
		return fmt.Errorf("no configuration loaded")
	}
	return runJWTIssuer(ctx, cfg, fv)
}

const maxBrowserCookieBytes = 4096

type headerRecorder struct {
	header http.Header
}

func (r *headerRecorder) Header() http.Header         { return r.header }
func (r *headerRecorder) Write(p []byte) (int, error) { return len(p), nil }
func (r *headerRecorder) WriteHeader(int)             {}

func warnCookieSize(ctx context.Context, signer jwtutil.Signer, opts []jwtutil.JWTIssuerOption) {
	probeOpts := append(slices.Clone(opts), jwtutil.WithLogger(slog.New(slog.DiscardHandler)))
	probeHandler, err := jwtutil.NewJWTIssuer(signer, probeOpts...)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return
	}
	rec := &headerRecorder{header: make(http.Header)}
	probeHandler.ServeHTTP(rec, req)
	if cookieHdr := rec.header.Get("Set-Cookie"); len(cookieHdr) > maxBrowserCookieBytes {
		fmt.Fprintf(stderr, "warning: Set-Cookie header is %d bytes, exceeding the %d-byte browser cookie limit (browsers will drop it); recreate the key with --algorithm=mldsa44 or ed25519\n", len(cookieHdr), maxBrowserCookieBytes) //nolint:errcheck
	}
}
