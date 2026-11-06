// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every resource builds an item path by concatenating an id — `"/sdk/flows/" + id` — and the client
// appends that to the base URL with no escaping. These tests pin what happens when an id is not the
// UUID the service normally hands out.
//
// The one that matters most is the EMPTY id: it turns a delete-one-item request into a request
// against the collection. That is a provider bug away from data loss, not an attack.

func pathProbeClient(t *testing.T, seen *string, query *string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = r.URL.Path
		*query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "ws"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestPathGuardRefusesRetargetingIDs(t *testing.T) {
	var seen, query string
	c := pathProbeClient(t, &seen, &query)

	for name, tc := range map[string]struct{ id, wantErrContains string }{
		"empty id addresses the collection": {"", "empty segment"},
		"parent traversal":                  {"../team", `".." segment`},
		"traversal deeper in the id":        {"x/../../team", `".." segment`},
		"percent-encoded traversal":         {"x%2F..%2Fteam", "percent-decoding"},
		"single dot segment":                {".", `"." segment`},
		"fragment truncates the path":       {"x#frag", "fragment"},
	} {
		t.Run(name, func(t *testing.T) {
			seen, query = "", ""
			_, err := c.Do(context.Background(), "DELETE", "/sdk/flows/"+tc.id, nil)
			if err == nil {
				t.Fatalf("id %q was accepted; the request went out as %q", tc.id, seen)
			}
			if !strings.Contains(err.Error(), tc.wantErrContains) {
				t.Errorf("error does not explain the refusal: want it to mention %q, got %q",
					tc.wantErrContains, err)
			}
			if seen != "" {
				t.Errorf("the request was SENT despite the error, as %q — the guard must refuse "+
					"before the round trip", seen)
			}
		})
	}
}

// net/http already refuses control characters in a request target, so an id cannot inject a header.
// Pinned because it is load-bearing: checkPath deliberately does not check for CRLF.
func TestPathGuardRelieOnNetHTTPForCRLF(t *testing.T) {
	var seen, query string
	c := pathProbeClient(t, &seen, &query)
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows/x\r\nX-Evil: 1", nil); err == nil {
		t.Fatal("a CRLF in the path was accepted; header injection may be possible")
	}
	if seen != "" {
		t.Errorf("request was sent as %q", seen)
	}
}

// The guard must not break the two legitimate shapes that look unusual.
func TestPathGuardAllowsLegitimatePaths(t *testing.T) {
	var seen, query string
	c := pathProbeClient(t, &seen, &query)

	t.Run("an S3 object key as a document id keeps its slashes", func(t *testing.T) {
		// acxd_knowledge_base_document.document_id IS an S3 key and legitimately contains `/`.
		// Escaping separators wholesale would break this resource, so only traversal is refused.
		seen, query = "", ""
		const p = "/sdk/knowledge-bases/3f1c-uuid/documents/manuals/2026/policy.pdf"
		if _, err := c.Do(context.Background(), "PUT", p, map[string]any{"contentType": "application/pdf"}); err != nil {
			t.Fatalf("a nested document id was refused: %v", err)
		}
		if seen != p {
			t.Errorf("path was altered: got %q want %q", seen, p)
		}
	})

	t.Run("a caller-supplied query survives", func(t *testing.T) {
		// data.acxd_application_build_diff sends previousBuildIdentifier. A `?` the caller added is
		// legitimate; the guard must not confuse it with one arriving inside an id.
		seen, query = "", ""
		_, err := c.Do(context.Background(), "GET",
			"/sdk/applications/app-1/builds/b-2/diff?previousBuildIdentifier=b-1", nil)
		if err != nil {
			t.Fatalf("a legitimate query was refused: %v", err)
		}
		if seen != "/sdk/applications/app-1/builds/b-2/diff" || query != "previousBuildIdentifier=b-1" {
			t.Errorf("path/query mangled: path=%q query=%q", seen, query)
		}
	})

	t.Run("collection paths still work", func(t *testing.T) {
		seen, query = "", ""
		if _, err := c.Do(context.Background(), "GET", "/sdk/flows", nil); err != nil {
			t.Fatalf("a collection read was refused: %v", err)
		}
		if seen != "/sdk/flows" {
			t.Errorf("got %q", seen)
		}
	})
}

// KNOWN RESIDUAL GAP, pinned so it is a decision rather than a surprise.
//
// An id containing `?` still retargets the request: the client cannot distinguish a query the CALLER
// added (legitimate — the build-diff read) from one that arrived inside an id. The consequence is
// bounded: the request addresses a DIFFERENT id rather than a different route, and since the injected
// id is not one the service issued it answers 404. Closing it properly means passing the query
// separately from the path, which is a signature change across every caller.
func TestPathGuardDoesNotCatchQueryInsideAnID(t *testing.T) {
	var seen, query string
	c := pathProbeClient(t, &seen, &query)
	if _, err := c.Do(context.Background(), "DELETE", "/sdk/flows/x?injected=1", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seen != "/sdk/flows/x" || query != "injected=1" {
		t.Fatalf("behaviour changed — update this test and the note on checkPath: path=%q query=%q",
			seen, query)
	}
	t.Log("documented gap: an id containing `?` addresses /sdk/flows/x, not the id as written")
}

// An `http://` endpoint to a routable host would put the API token on the wire in cleartext. The
// token does not expire, so that is a permanent credential leak from a single request — and the
// realistic cause is a typo or a copied proxy URL, not an attacker.
func TestEndpointRefusesCleartextToRemoteHosts(t *testing.T) {
	for _, bad := range []string{
		"http://api.acxd.connect.ca-central-1.amazonaws.com",
		"http://10.0.0.5:8080",
		"http://acxd-proxy.internal.example.com/stage",
		"http://[2001:db8::1]:9000",
		"http://127.0.0.1.evil.example.com", // a loopback-looking NAME that resolves anywhere
	} {
		err := ValidateEndpoint(bad)
		if err == nil {
			t.Errorf("%q was accepted; the API token would be sent in cleartext", bad)
			continue
		}
		if !strings.Contains(err.Error(), "cleartext") {
			t.Errorf("%q was refused for the wrong reason: %v", bad, err)
		}
	}
}

// Loopback http must keep working: it is how every httptest-backed test in this repo reaches a fake
// server, and the whole 127.0.0.0/8 block plus both IPv6 spellings count.
func TestEndpointAllowsLoopbackCleartext(t *testing.T) {
	for _, ok := range []string{
		"http://127.0.0.1:8080",
		"http://127.0.0.53",
		"http://localhost:9999",
		"http://LocalHost",
		"http://[::1]:1234",
		"https://api.acxd.connect.ca-central-1.amazonaws.com",
	} {
		if err := ValidateEndpoint(ok); err != nil {
			t.Errorf("%q was refused but is legitimate: %v", ok, err)
		}
	}
}

// An oversized response must be refused with an explanation, not buffered until the Terraform process
// is OOM-killed. A provider killed mid-apply leaves state and reality disagreeing, which is worse than
// any error message.
func TestOversizedResponseIsRefused(t *testing.T) {
	// Stream slightly more than the cap without allocating it: the handler writes in chunks, so this
	// test costs bandwidth on loopback rather than 64 MiB of test-process memory.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := make([]byte, 1<<20) // 1 MiB of zero bytes; content does not matter
		for i := range chunk {
			chunk[i] = 'a'
		}
		for written := 0; written <= maxResponseBytes; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return // client hung up, which is the expected outcome
			}
		}
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "ws"})
	if err != nil {
		t.Fatal(err)
	}
	c.wait = func(context.Context, time.Duration) error { return nil }

	_, err = c.Do(context.Background(), "GET", "/sdk/flows", nil)
	if err == nil {
		t.Fatal("a response larger than the cap was accepted")
	}
	if !strings.Contains(err.Error(), "exceeded") {
		t.Errorf("the error does not explain the refusal: %v", err)
	}
}

// A normal-sized response must be unaffected — the cap has three orders of magnitude of headroom over
// the largest real payload (a full flow node graph), so it must never fire in practice.
func TestNormalResponseIsUnaffectedByTheCap(t *testing.T) {
	big := `{"items":[` + strings.Repeat(`{"flowId":"padpadpadpad"},`, 20000) + `{"flowId":"last"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()
	c, err := New(Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "ws"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(context.Background(), "GET", "/sdk/flows", nil)
	if err != nil {
		t.Fatalf("a %d-byte response was refused: %v", len(big), err)
	}
	items, _ := res.Body["items"].([]any)
	if len(items) != 20001 {
		t.Errorf("body was truncated: got %d items", len(items))
	}
}
