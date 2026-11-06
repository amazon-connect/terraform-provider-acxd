// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
)

// dsListAll's pagination contract, which the b71475f review never covered.
//
// It backs every list data source (data.acxd_applications, data.acxd_workspaces, …). Its own
// comment says "Truncating instead would be worse than erroring — it produces a wrong 'not found'
// for a name that really does exist", and for the repeated-token case the code did exactly the
// truncating: `if tok == "" || tok == next { return out, nil }`. A server echoing one nextToken
// would have yielded a short list reported as SUCCESS, and a config filtering that list by name
// would conclude a workspace or application does not exist.
//
// listFindErr already treated a repeated token as unwalkable. These two walk the same API and had
// to agree; now they do.
func TestDsListAllPagination(t *testing.T) {
	newClient := func(t *testing.T, url string) *client.Client {
		t.Helper()
		c, err := client.New(client.Config{
			Endpoint: url, APIToken: "acxd_live_x", WorkspaceID: "ws", Region: "ca-central-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("walks every page and concatenates", func(t *testing.T) {
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("content-type", "application/json")
			switch r.URL.Query().Get("nextToken") {
			case "":
				_, _ = w.Write([]byte(`{"items":[{"name":"a"}],"nextToken":"t1"}`))
			case "t1":
				_, _ = w.Write([]byte(`{"items":[{"name":"b"}],"nextToken":"t2"}`))
			default:
				_, _ = w.Write([]byte(`{"items":[{"name":"c"}]}`))
			}
		}))
		defer srv.Close()
		got, err := dsListAll(t.Context(), newClient(t, srv.URL), "/sdk/things")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 3 || hits != 3 {
			t.Errorf("got %d items over %d requests, want 3 over 3", len(got), hits)
		}
	})

	t.Run("a REPEATED token is an error, not a short list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			// Always the same token: the server claims more data but never advances.
			_, _ = w.Write([]byte(`{"items":[{"name":"a"}],"nextToken":"stuck"}`))
		}))
		defer srv.Close()
		got, err := dsListAll(t.Context(), newClient(t, srv.URL), "/sdk/things")
		if err == nil {
			t.Fatalf("returned %d items and no error; a caller filtering this list by name would "+
				"conclude a record does not exist when it is merely on an unreachable page", len(got))
		}
		if got != nil {
			t.Errorf("returned a partial list (%d items) alongside the error; callers must not be "+
				"able to use it", len(got))
		}
		if !strings.Contains(err.Error(), "same nextToken twice") {
			t.Errorf("error does not explain the cause: %v", err)
		}
	})

	t.Run("the page cap errors rather than truncating", func(t *testing.T) {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			w.Header().Set("content-type", "application/json")
			// A fresh token every time: walkable in principle, endless in practice.
			_, _ = w.Write([]byte(`{"items":[{"name":"x"}],"nextToken":"t` + itoa(n) + `"}`))
		}))
		defer srv.Close()
		got, err := dsListAll(t.Context(), newClient(t, srv.URL), "/sdk/things")
		if err == nil {
			t.Fatalf("returned %d items and no error past the page cap", len(got))
		}
		if !strings.Contains(err.Error(), "50 pages") {
			t.Errorf("error does not name the cap: %v", err)
		}
	})

	t.Run("a missing items array is an error, not an empty list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
		}))
		defer srv.Close()
		if _, err := dsListAll(t.Context(), newClient(t, srv.URL), "/sdk/things"); err == nil {
			t.Error("an unrecognised body read as an empty list; that is a false 'nothing exists'")
		}
	})
}
