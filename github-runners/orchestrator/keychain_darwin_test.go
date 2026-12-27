// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"testing"

	"cloudeng.io/webapp/webappcmd"
	"cloudeng.io/webapp/webauth/jwtutil/jwtcmd"
)

// TestUsesKeychain covers when the keychain is set up: only for a
// configuration that reads or writes it, so that one that does not is never
// stopped by a keychain that cannot be reached.
func TestUsesKeychain(t *testing.T) {
	withItem := func(item string) webappcmd.ServerTLSConfig {
		var c webappcmd.ServerTLSConfig
		c.SelfSignedKeychainItem = item
		return c
	}
	for _, tc := range []struct {
		name string
		cfg  Config
		want bool
	}{
		{"nothing", Config{}, false},
		{"keychain items", Config{ICloudKeychain: ICloudKeychainConfig{Items: []string{"key"}}}, true},
		{"web ui certificate in the keychain", Config{WebUI: WebUIConfig{TLSCerts: withItem("webui-tls")}}, true},
		{"jwt issuer certificate in the keychain", Config{JWTIssuer: &jwtcmd.IssuerConfig{TLSCerts: withItem("jwt-tls")}}, true},
		{"jwt issuer with its certificate elsewhere", Config{JWTIssuer: &jwtcmd.IssuerConfig{}}, false},
	} {
		if got := tc.cfg.usesKeychain(); got != tc.want {
			t.Errorf("%v: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
