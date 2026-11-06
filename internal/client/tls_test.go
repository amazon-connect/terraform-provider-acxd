// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The client must refuse a server that offers only TLS 1.0 or 1.1, and must not weaken
// certificate verification. Go's client default is already TLS 1.2, but newTransport pins it,
// and this test pins newTransport.
func TestTransportRefusesTLSBelow12(t *testing.T) {
	tr := newTransport()
	if tr.TLSClientConfig == nil {
		t.Fatal("the transport must set an explicit TLS configuration")
	}
	if got := tr.TLSClientConfig.MinVersion; got != tls.VersionTLS12 {
		t.Fatalf("TLS minimum must be 1.2 (%#x), got %#x", tls.VersionTLS12, got)
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("certificate verification must never be disabled")
	}
	if tr.Proxy == nil {
		t.Fatal("cloning the default transport must keep proxy-from-environment")
	}

	for _, v := range []struct {
		name string
		max  uint16
	}{{"TLS 1.0", tls.VersionTLS10}, {"TLS 1.1", tls.VersionTLS11}} {
		t.Run(v.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"items":[]}`))
			}))
			srv.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: v.max}
			srv.StartTLS()
			defer srv.Close()
			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())

			// Control: a client that allows old TLS can connect, so the server really is
			// serving this version and the refusal below is about the version, not trust.
			permissive := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
				RootCAs: roots, MinVersion: tls.VersionTLS10, MaxVersion: v.max,
			}}}
			res, err := permissive.Get(srv.URL)
			if err != nil {
				t.Skipf("this Go runtime will not negotiate %s at all, so there is nothing to refuse: %v", v.name, err)
			}
			_ = res.Body.Close()

			c, err := New(Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "w"})
			if err != nil {
				t.Fatal(err)
			}
			c.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
			if _, err := c.Do(t.Context(), "GET", "/sdk/workspaces", nil); err == nil {
				t.Fatalf("a server offering only %s must be refused", v.name)
			}
		})
	}

	// And a TLS 1.2+ server with a trusted certificate works, so the refusals above are not a
	// client that refuses everything.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c, err := New(Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	if _, err := c.Do(t.Context(), "GET", "/sdk/workspaces", nil); err != nil {
		t.Fatalf("a TLS 1.2+ server with a trusted certificate must work: %v", err)
	}
}
