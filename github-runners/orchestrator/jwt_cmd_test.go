// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"crypto/mldsa"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloudeng.io/cmdutil"
	"cloudeng.io/cmdutil/keys"
	"cloudeng.io/cmdutil/keys/keyscmd"
	"cloudeng.io/webapp/cookies"
	"cloudeng.io/webapp/webauth/jwtutil"
	"cloudeng.io/webapp/webauth/jwtutil/jwtcmd"
	"github.com/cloudengio/citools/runners/macos/orchestrator/internal/ui"
	"github.com/lestrrat-go/jwx/v4/jwt"
)

func TestJWTCreate(t *testing.T) {
	ctx := context.Background()
	ims := keys.NewInMemoryKeyStore()
	ctx = keys.ContextWithKeyStore(ctx, ims)

	cmd := JWTCommand{}
	filename := filepath.Join(t.TempDir(), "orch-key-1.json")

	// Test 1: Create a new key pair, written to filename.
	flags := &JWTCreateFlags{CreateFlags: jwtcmd.CreateFlags{
		KeyID:   "orch-key-1",
		KeyUser: "testuser",
		Update:  false,
	}}
	if err := cmd.Create(ctx, flags, []string{filename}); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// Test 1a: a single argument is required.
	if err := cmd.Create(ctx, flags, nil); err == nil {
		t.Error("expected an error when no filename argument is given")
	}
	if err := cmd.Create(ctx, flags, []string{filename, "extra"}); err == nil {
		t.Error("expected an error when more than one filename argument is given")
	}

	// Verify key was written to filename.
	info, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, filename)
	if err != nil {
		t.Fatalf("ReadKeyInfoFromLocalJSON failed: %v", err)
	}
	if info.ID != "orch-key-1" || info.User != "testuser" {
		t.Fatalf("unexpected key info: %+v", info)
	}

	// Verify that the stored key can be used to sign a token and that the
	// public key stored alongside it verifies that token.
	kctx := keys.ContextWithKey(ctx, info)
	signed, err := signTestToken(t, kctx, info)
	if err != nil {
		t.Fatalf("signing with the stored key: %v", err)
	}
	validator, err := jwtutil.ValidatorForKeys(kctx, info)
	if err != nil {
		t.Fatalf("ValidatorForKeys failed: %v", err)
	}
	if _, err := validator.ParseAndValidate(kctx, signed); err != nil {
		t.Fatalf("the stored public key does not verify the stored private key: %v", err)
	}

	// Verify key was added to in-memory keystore in context.
	if _, found := ims.Get("testuser", "orch-key-1"); !found {
		t.Errorf("key was not added to context keystore")
	}

	// Test 2: Creating the same file again without update should fail, and
	// must not touch the existing file.
	if err := cmd.Create(ctx, flags, []string{filename}); err == nil {
		t.Fatalf("expected error on duplicate key creation without update flag")
	}
	unchanged, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, filename)
	if err != nil {
		t.Fatalf("ReadKeyInfoFromLocalJSON failed: %v", err)
	}
	if string(unchanged.Token().Value()) != string(info.Token().Value()) {
		t.Errorf("the existing key was overwritten despite update=false")
	}

	// Test 3: Creating the same file with update should succeed and produce
	// a new key pair.
	flags.Update = true
	if err := cmd.Create(ctx, flags, []string{filename}); err != nil {
		t.Fatalf("Create with update failed: %v", err)
	}
	updated, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, filename)
	if err != nil {
		t.Fatalf("ReadKeyInfoFromLocalJSON failed: %v", err)
	}
	if string(updated.Token().Value()) == string(info.Token().Value()) {
		t.Errorf("Create with update=true did not generate a new key")
	}

	// Test 4: Create an ML-DSA-44 key pair, verify signing and public-key
	// verification, and check unsupported algorithm rejection.
	t.Run("algorithm/mldsa44", func(t *testing.T) {
		alg := "mldsa44"
		algFile := filepath.Join(t.TempDir(), "orch-"+alg+".json")
		algFlags := &JWTCreateFlags{CreateFlags: jwtcmd.CreateFlags{
			KeyID:     "orch-" + alg,
			KeyUser:   "testuser",
			Algorithm: jwtcmd.Algorithm(alg),
		}}
		if err := cmd.Create(ctx, algFlags, []string{algFile}); err != nil {
			t.Fatalf("Create %s failed: %v", alg, err)
		}
		algInfo, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, algFile)
		if err != nil {
			t.Fatalf("ReadKeyInfoFromLocalJSON %s failed: %v", alg, err)
		}
		pubInfo, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, strings.TrimSuffix(algFile, ".json")+".pub.json")
		if err != nil {
			t.Fatalf("ReadKeyInfoFromLocalJSON pub %s failed: %v", alg, err)
		}
		kctx := keys.ContextWithKey(ctx, algInfo)
		signed, err := signTestToken(t, kctx, algInfo)
		if err != nil {
			t.Fatalf("signing with %s key: %v", alg, err)
		}
		validator, err := jwtutil.ValidatorForKeys(ctx, pubInfo)
		if err != nil {
			t.Fatalf("ValidatorForKeys %s failed: %v", alg, err)
		}
		if _, err := validator.ParseAndValidate(ctx, signed); err != nil {
			t.Fatalf("public key %s failed to verify signed token: %v", alg, err)
		}
	})

	for _, badAlg := range []string{"mldsa65", "mldsa87", "rs256"} {
		if err := cmd.Create(ctx, &JWTCreateFlags{CreateFlags: jwtcmd.CreateFlags{
			KeyID:     "bad-alg-key",
			KeyUser:   "testuser",
			Algorithm: jwtcmd.Algorithm(badAlg),
		}}, []string{filepath.Join(t.TempDir(), "bad.json")}); err == nil {
			t.Errorf("expected an error for unsupported signing algorithm %q", badAlg)
		}
	}

	// Test 5: the key ID defaults to defaultJWTKeyID and the algorithm to
	// ML-DSA-44.
	defFile := filepath.Join(t.TempDir(), "default.json")
	if err := cmd.Create(ctx, &JWTCreateFlags{CreateFlags: jwtcmd.CreateFlags{KeyUser: "testuser"}}, []string{defFile}); err != nil {
		t.Fatalf("Create with defaults failed: %v", err)
	}
	defInfo, err := keyscmd.ReadKeyInfoFromLocalJSON(ctx, defFile)
	if err != nil {
		t.Fatalf("ReadKeyInfoFromLocalJSON failed: %v", err)
	}
	if defInfo.ID != defaultJWTKeyID {
		t.Errorf("got key ID %q, want %q", defInfo.ID, defaultJWTKeyID)
	}
	if raw, err := os.ReadFile(defFile); err != nil || !strings.Contains(string(raw), `"ML-DSA-44"`) {
		t.Errorf("expected an ML-DSA-44 key, got %s, %v", raw, err)
	}
}

func TestJWTIssuer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create the signing key and add it directly to the context's keystore
	// (JWTCommand.Issuer reads it via jwtutil.SignerForKey, which does not
	// itself know about keychains or local files).
	keyInfo, err := jwtutil.NewED25519KeyInfo("alice", "serve-key-1")
	if err != nil {
		t.Fatalf("NewED25519KeyInfo failed: %v", err)
	}
	ctx = keys.ContextWithKey(ctx, keyInfo)

	cfg := Config{
		JWTIssuer: &jwtcmd.IssuerConfig{
			JWTCookieSignerConfig: jwtutil.JWTCookieSignerConfig{
				JWTCookieConfig: jwtutil.JWTCookieConfig{
					Name:     "orch_jwt",
					Insecure: true, // plain HTTP for testing
					ScopeAndDuration: cookies.ScopeAndDuration{
						Domain:   "127.0.0.1",
						Path:     "/",
						Duration: time.Hour,
					},
				},
				JWTSignerConfig: jwtutil.JWTSignerConfig{
					Issuer:   "github-runner-orchestrator",
					Audience: []string{"orchestrator"},
				},
			},
			SigningKey: keyInfo.KeySpec(),
		},
	}
	ctx = cmdutil.ContextWithValue(ctx, cfg)

	// Set up capture of the generated auth URL via jwtOpenBrowserFn.
	urlCh := make(chan string, 1)
	origOpenBrowser := jwtOpenBrowserFn
	defer func() { jwtOpenBrowserFn = origOpenBrowser }()
	jwtOpenBrowserFn = func(u string) error {
		urlCh <- u
		return nil
	}

	cmd := JWTCommand{}
	issuerFlags := &JWTIssuerFlags{IssuerFlags: jwtcmd.IssuerFlags{
		Address:     "127.0.0.1:0",
		OneShot:     true,
		OpenBrowser: true,
	}}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- cmd.Issuer(ctx, issuerFlags, nil)
	}()

	// Wait for the auth URL to be printed/opened.
	var authURL string
	select {
	case authURL = <-urlCh:
	case err := <-serveErrCh:
		t.Fatalf("Issuer failed early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for auth URL")
	}

	parsedURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("invalid auth URL %q: %v", authURL, err)
	}
	if !strings.HasPrefix(parsedURL.Path, "/auth/") {
		t.Fatalf("expected /auth/ prefix in %s", parsedURL.Path)
	}

	// Verify that requesting an unauthenticated path returns 404.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}

	baseURL := "http://" + parsedURL.Host
	resp, err := client.Get(baseURL + "/unauthorized")
	if err != nil {
		t.Fatalf("GET /unauthorized: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 for /unauthorized, got %d", resp.StatusCode)
	}

	// Now request the random auth URL to obtain the JWT cookie.
	resp, err = client.Get(authURL)
	if err != nil {
		t.Fatalf("GET authURL: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for authURL, got %d", resp.StatusCode)
	}

	// Verify that the cookie was stored in the client jar.
	respCookies := client.Jar.Cookies(parsedURL)
	var foundCookie *http.Cookie
	for _, ck := range respCookies {
		if ck.Name == "orch_jwt" {
			foundCookie = ck
			break
		}
	}
	if foundCookie == nil {
		t.Fatalf("cookie orch_jwt was not set in client jar")
	}

	// Verify that Issuer exits cleanly after one-shot request.
	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("Issuer returned error on one-shot exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for one-shot server shutdown")
	}

	// Verify the JWT in the cookie using the public key stored with the
	// signing key.
	validator, err := jwtutil.ValidatorForKeys(ctx, keyInfo)
	if err != nil {
		t.Fatalf("ValidatorForKeys: %v", err)
	}
	tok, err := validator.ParseAndValidate(ctx, []byte(foundCookie.Value))
	if err != nil {
		t.Fatalf("token validation failed: %v", err)
	}
	sub, _ := tok.Subject()
	if sub != "alice" {
		t.Errorf("expected subject alice, got %q", sub)
	}
	iss, _ := tok.Issuer()
	if iss != "github-runner-orchestrator" {
		t.Errorf("expected issuer github-runner-orchestrator, got %q", iss)
	}
}

func TestJWTIssuerEmptyAddress(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyInfo, err := jwtutil.NewED25519KeyInfo("alice", "empty-addr-key")
	if err != nil {
		t.Fatalf("NewED25519KeyInfo failed: %v", err)
	}
	ctx = keys.ContextWithKey(ctx, keyInfo)

	cfg := Config{
		JWTIssuer: &jwtcmd.IssuerConfig{
			JWTCookieSignerConfig: jwtutil.JWTCookieSignerConfig{
				JWTCookieConfig: jwtutil.JWTCookieConfig{
					Name:     "orch_jwt",
					Insecure: true,
					ScopeAndDuration: cookies.ScopeAndDuration{
						Domain:   "127.0.0.1",
						Path:     "/",
						Duration: time.Hour,
					},
				},
				JWTSignerConfig: jwtutil.JWTSignerConfig{
					Issuer:   "github-runner-orchestrator",
					Audience: []string{"orchestrator"},
				},
			},
			SigningKey: keyInfo.KeySpec(),
		},
	}

	flags := jwtcmd.IssuerFlags{
		Address:     "", // An empty address defaults to 127.0.0.1:0
		OneShot:     true,
		OpenBrowser: true,
	}

	urlCh := make(chan string, 1)
	origOpenBrowser := jwtOpenBrowserFn
	defer func() { jwtOpenBrowserFn = origOpenBrowser }()
	jwtOpenBrowserFn = func(u string) error {
		urlCh <- u
		return nil
	}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- runJWTIssuer(ctx, cfg, flags)
	}()

	select {
	case authURL := <-urlCh:
		parsed, err := url.Parse(authURL)
		if err != nil {
			t.Fatalf("invalid auth URL: %v", err)
		}
		if !strings.HasPrefix(parsed.Host, "127.0.0.1:") {
			t.Errorf("expected loopback host starting with 127.0.0.1:, got %q", parsed.Host)
		}
		resp, err := http.Get(authURL)
		if err != nil {
			t.Fatalf("GET auth URL: %v", err)
		}
		_ = resp.Body.Close()
	case err := <-serveErrCh:
		t.Fatalf("runJWTIssuer failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	if err := <-serveErrCh; err != nil {
		t.Fatalf("expected clean shutdown, got %v", err)
	}
}

func TestGetJWTValidator(t *testing.T) {
	ctx := context.Background()
	ims := keys.NewInMemoryKeyStore()
	ctx = keys.ContextWithKeyStore(ctx, ims)

	info1, err := jwtutil.NewED25519KeyInfo("user1", "key-1")
	if err != nil {
		t.Fatalf("NewED25519KeyInfo: %v", err)
	}
	ims.Add(info1)
	tokBytes, err := signTestToken(t, ctx, info1)
	if err != nil {
		t.Fatalf("signTestToken: %v", err)
	}

	// Case 1: a configured verification key validates a token signed by it.
	cfg := Config{
		WebUI: WebUIConfig{
			JWTVerification: testVerifierConfig("orch_jwt", info1.KeySpec()),
		},
	}
	v1, err := getJWTValidator(ctx, cfg)
	if err != nil {
		t.Fatalf("getJWTValidator: %v", err)
	}
	if _, err := v1.ParseAndValidate(ctx, tokBytes); err != nil {
		t.Errorf("ParseAndValidate: %v", err)
	}

	// Case 1b: an ML-DSA-44 verification key validates a token signed by it.
	mldsaInfo, err := jwtutil.NewMLDSAKeyInfo("user1", "key-mldsa44", mldsa.MLDSA44())
	if err != nil {
		t.Fatalf("NewMLDSAKeyInfo: %v", err)
	}
	ims.Add(mldsaInfo)
	mldsaTokBytes, err := signTestToken(t, ctx, mldsaInfo)
	if err != nil {
		t.Fatalf("signTestToken mldsa44: %v", err)
	}
	cfgMLDSA := Config{
		WebUI: WebUIConfig{
			JWTVerification: testVerifierConfig("orch_jwt", mldsaInfo.KeySpec()),
		},
	}
	vMLDSA, err := getJWTValidator(ctx, cfgMLDSA)
	if err != nil {
		t.Fatalf("getJWTValidator mldsa44: %v", err)
	}
	if _, err := vMLDSA.ParseAndValidate(ctx, mldsaTokBytes); err != nil {
		t.Errorf("ParseAndValidate mldsa44: %v", err)
	}

	// Case 2: no web_ui.jwt_verifier configured fails.
	if _, err := getJWTValidator(ctx, Config{}); err == nil {
		t.Error("getJWTValidator: got nil error, want an error when JWTVerification is unconfigured")
	}

	// Case 3: a configured but nonexistent verification key fails.
	cfgMissing := Config{
		WebUI: WebUIConfig{
			JWTVerification: testVerifierConfig("orch_jwt", keys.KeySpec{ID: "nonexistent", User: "user1"}),
		},
	}
	if _, err := getJWTValidator(ctx, cfgMissing); !errors.Is(err, jwtutil.ErrKeyNotFound) {
		t.Errorf("getJWTValidator: got %v, want ErrKeyNotFound for a nonexistent key", err)
	}

	// Case 4: the configured issuer and audience are enforced.
	other, err := jwt.NewBuilder().Subject("test").IssuedAt(time.Now()).
		Issuer("someone-else").Audience([]string{"orchestrator"}).
		Expiration(time.Now().Add(time.Hour)).Build()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jwtutil.SignerForKey(ctx, info1.KeySpec())
	if err != nil {
		t.Fatal(err)
	}
	otherBytes, err := signer.Sign(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v1.ParseAndValidate(ctx, otherBytes); err == nil {
		t.Error("ParseAndValidate: got nil error for a token from a different issuer")
	}
}

// signTestToken signs a token with the key described by info, which must be
// present in the key store in ctx.
func signTestToken(t *testing.T, ctx context.Context, info keys.Info) ([]byte, error) {
	t.Helper()
	signer, err := jwtutil.SignerForKey(ctx, info.KeySpec())
	if err != nil {
		return nil, err
	}
	tok, err := jwt.NewBuilder().Subject("test").IssuedAt(time.Now()).
		Issuer("github-runner-orchestrator").Audience([]string{"orchestrator"}).
		Expiration(time.Now().Add(time.Hour)).Build()
	if err != nil {
		return nil, err
	}
	return signer.Sign(ctx, tok)
}

type testUI struct {
	notifyCh chan [2]string
}

func (u *testUI) Confirm(_, _ string) bool { return false }
func (u *testUI) Notify(title, message string) {
	if u.notifyCh != nil {
		u.notifyCh <- [2]string{title, message}
	}
}
func (u *testUI) ShowLog(_, _ string, _ []byte, _ string) {}
func (u *testUI) Start(ctx context.Context, _ ui.Handler, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}
func (u *testUI) Stop()             {}
func (u *testUI) IsAvailable() bool { return true }

func TestRunUIHandlerOnIssueJWT(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	uiMock := &testUI{notifyCh: make(chan [2]string, 10)}

	// Subtest 1: unconfigured JWTIssuer triggers a notification.
	t.Run("unconfigured JWTIssuer notifies user", func(t *testing.T) {
		handler := &runUIHandler{
			ctx: ctx,
			cfg: Config{},
			ui:  uiMock,
		}
		handler.OnIssueJWT()
		select {
		case note := <-uiMock.notifyCh:
			if note[0] != dialogTitle || !strings.Contains(note[1], "not configured") {
				t.Errorf("unexpected notification: %v", note)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for notification")
		}
	})

	// Subtest 2: configured JWTIssuer serves cookie and redirects.
	t.Run("configured JWTIssuer serves cookie and redirects", func(t *testing.T) {
		keyInfo, err := jwtutil.NewED25519KeyInfo("alice", "ui-jwt-key")
		if err != nil {
			t.Fatalf("NewED25519KeyInfo failed: %v", err)
		}
		ctxKey := keys.ContextWithKey(ctx, keyInfo)

		cfg := Config{
			JWTIssuer: &jwtcmd.IssuerConfig{
				JWTCookieSignerConfig: jwtutil.JWTCookieSignerConfig{
					JWTCookieConfig: jwtutil.JWTCookieConfig{
						Name:     "orch_jwt",
						Insecure: true,
						ScopeAndDuration: cookies.ScopeAndDuration{
							Domain:   "127.0.0.1",
							Path:     "/",
							Duration: time.Hour,
						},
					},
					JWTSignerConfig: jwtutil.JWTSignerConfig{
						Issuer:   "github-runner-orchestrator",
						Audience: []string{"orchestrator"},
					},
				},
				SigningKey: keyInfo.KeySpec(),
				Redirect:   "http://127.0.0.1:8088/webui",
			},
		}

		urlCh := make(chan string, 1)
		origOpenBrowser := jwtOpenBrowserFn
		defer func() { jwtOpenBrowserFn = origOpenBrowser }()
		jwtOpenBrowserFn = func(u string) error {
			urlCh <- u
			return nil
		}

		handler := &runUIHandler{
			ctx: ctxKey,
			cfg: cfg,
			ui:  uiMock,
		}
		handler.OnIssueJWT()

		var authURL string
		select {
		case authURL = <-urlCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for auth URL to open in browser")
		}

		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookiejar: %v", err)
		}
		client := &http.Client{
			Jar: jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: 5 * time.Second,
		}
		resp, err := client.Get(authURL)
		if err != nil {
			t.Fatalf("GET auth URL: %v", err)
		}
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
			t.Errorf("expected redirect status, got %d", resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		if loc != "http://127.0.0.1:8088/webui" {
			t.Errorf("expected redirect to http://127.0.0.1:8088/webui, got %q", loc)
		}

		parsed, _ := url.Parse(authURL)
		cookiesList := jar.Cookies(parsed)
		found := false
		for _, ck := range cookiesList {
			if ck.Name == "orch_jwt" {
				found = true
				break
			}
		}
		if !found {
			t.Error("cookie orch_jwt was not found in cookie jar")
		}
	})
}
