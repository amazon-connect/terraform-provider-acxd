// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// fakeAppLanguages models the service as measured on 2026-11-23: an application holds its
// settings and PATCH replaces them. The knobs simulate what the real service has not done yet but
// could: drop languages on update too, answer a GET without settings, fail PATCH.
type fakeAppLanguages struct {
	mu             sync.Mutex
	settings       map[string]any
	patches        int
	ignorePatch    bool // PATCH answers 200 but keeps the old settings
	getOmits       bool // GET answers 200 with no `settings`
	patchFailFirst int  // the first N PATCHes answer patchFailCode
	patchFailCode  int
}

func (f *fakeAppLanguages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("content-type", "application/json")
	if r.URL.Path != "/sdk/applications/app-1" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		out := map[string]any{"applicationId": "app-1"}
		if !f.getOmits {
			out["settings"] = f.settings
		}
		_ = json.NewEncoder(w).Encode(out)
	case http.MethodPatch:
		f.patches++
		if f.patches <= f.patchFailFirst {
			w.WriteHeader(f.patchFailCode)
			_, _ = w.Write([]byte(`{"message":"injected failure"}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if s, ok := body["settings"].(map[string]any); ok && !f.ignorePatch {
			f.settings = s
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"applicationId": "app-1", "settings": f.settings})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// What CreateApplication leaves behind today, whatever languages the request carried.
func createdEnglishOnly() map[string]any {
	return map[string]any{"languageCodes": []any{"en-US"}, "thresholds": map[string]any{"incomprehensionCount": 2.0}}
}

func settleBody(langs ...string) map[string]any {
	return map[string]any{"name": "a", "settings": map[string]any{"languageCodes": langs}, "flows": []any{}}
}

func fastSettleBackoff(t *testing.T) {
	t.Helper()
	old := settlePatchBackoff
	settlePatchBackoff = 0
	t.Cleanup(func() { settlePatchBackoff = old })
}

func settle(t *testing.T, f *fakeAppLanguages, body map[string]any) (string, error) {
	t.Helper()
	fastSettleBackoff(t)
	return settleCreatedSettings(context.Background(), newTestClient(t, f), "app-1", body)
}

func TestSettleCreatedSettings_ReappliesLanguagesCreateDropped(t *testing.T) {
	f := &fakeAppLanguages{settings: createdEnglishOnly()}
	warn, err := settle(t, f, settleBody("en-US", "es-US", "af-ZA"))
	if err != nil || warn != "" {
		t.Fatalf("settle: err=%v warn=%q", err, warn)
	}
	if f.patches != 1 {
		t.Errorf("want exactly one PATCH, got %d", f.patches)
	}
	if got := missingLanguageCodes(map[string]any{"languageCodes": []any{"en-US", "es-US", "af-ZA"}}, f.settings); len(got) != 0 {
		t.Errorf("languages still missing after settle: %v", got)
	}
}

func TestSettleCreatedSettings_NoPatchWhenLanguagesAlreadyKept(t *testing.T) {
	t.Run("single language", func(t *testing.T) {
		f := &fakeAppLanguages{settings: createdEnglishOnly()}
		if _, err := settle(t, f, settleBody("en-US")); err != nil || f.patches != 0 {
			t.Fatalf("err=%v patches=%d; nothing is missing, so nothing should be re-sent", err, f.patches)
		}
	})
	t.Run("server returns them in another order", func(t *testing.T) {
		f := &fakeAppLanguages{settings: map[string]any{"languageCodes": []any{"es-US", "en-US"}}}
		if _, err := settle(t, f, settleBody("en-US", "es-US")); err != nil || f.patches != 0 {
			t.Fatalf("err=%v patches=%d; order is not a mismatch", err, f.patches)
		}
	})
	t.Run("other settings differ but languages match", func(t *testing.T) {
		// The service normalizes some keys. That alone must not cost a write or a failure mode.
		f := &fakeAppLanguages{settings: createdEnglishOnly()}
		body := map[string]any{"settings": map[string]any{
			"languageCodes": []string{"en-US"},
			"thresholds":    map[string]any{"incomprehensionCount": int64(5)},
		}}
		if _, err := settle(t, f, body); err != nil || f.patches != 0 {
			t.Fatalf("err=%v patches=%d", err, f.patches)
		}
	})
}

func TestSettleCreatedSettings_UnreadableSettingsAreNotAPass(t *testing.T) {
	t.Run("GET carries no settings", func(t *testing.T) {
		f := &fakeAppLanguages{settings: createdEnglishOnly(), getOmits: true}
		warn, err := settle(t, f, settleBody("en-US", "es-US"))
		if err != nil {
			t.Fatalf("settle: %v", err)
		}
		if f.patches != 1 {
			t.Errorf("an empty read is not evidence the languages took; want one PATCH, got %d", f.patches)
		}
		if !strings.Contains(warn, "could not confirm") {
			t.Errorf("the user must be told the result is unconfirmed, got %q", warn)
		}
	})
	t.Run("settings carry no languageCodes", func(t *testing.T) {
		f := &fakeAppLanguages{settings: map[string]any{"thresholds": map[string]any{}}}
		if _, err := settle(t, f, settleBody("en-US", "es-US")); err != nil {
			t.Fatalf("settle: %v", err)
		}
		if f.patches != 1 {
			t.Errorf("absent languageCodes must count as missing, not as matching; got %d PATCH", f.patches)
		}
	})
}

func TestSettleCreatedSettings_Failures(t *testing.T) {
	t.Run("languages still missing after PATCH", func(t *testing.T) {
		f := &fakeAppLanguages{settings: createdEnglishOnly(), ignorePatch: true}
		_, err := settle(t, f, settleBody("en-US", "es-US"))
		if err == nil {
			t.Fatal("a language the service never kept must fail the create, not pass silently")
		}
		if !strings.Contains(err.Error(), "es-US") || !strings.Contains(err.Error(), "app-1") {
			t.Errorf("the error must name the missing code and the application, got %q", err)
		}
	})
	t.Run("transient PATCH failures are retried", func(t *testing.T) {
		for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			f := &fakeAppLanguages{settings: createdEnglishOnly(), patchFailFirst: 2, patchFailCode: code}
			if _, err := settle(t, f, settleBody("en-US", "es-US")); err != nil {
				t.Errorf("%d twice then success must settle: %v", code, err)
			}
			if f.patches != 3 {
				t.Errorf("%d: want 3 PATCH attempts, got %d", code, f.patches)
			}
		}
	})
	t.Run("a 4xx is not retried and fails the create", func(t *testing.T) {
		f := &fakeAppLanguages{settings: createdEnglishOnly(), patchFailFirst: 99, patchFailCode: http.StatusBadRequest}
		_, err := settle(t, f, settleBody("en-US", "es-US"))
		if err == nil || f.patches != 1 {
			t.Fatalf("err=%v patches=%d; a validation error will not change on retry", err, f.patches)
		}
	})
	t.Run("persistent 5xx gives up after three attempts", func(t *testing.T) {
		f := &fakeAppLanguages{settings: createdEnglishOnly(), patchFailFirst: 99, patchFailCode: http.StatusInternalServerError}
		if _, err := settle(t, f, settleBody("en-US", "es-US")); err == nil || f.patches != 3 {
			t.Fatalf("err=%v patches=%d", err, f.patches)
		}
	})
}

func TestSettleCreatedSettings_NoLanguagesDeclaredIsANoop(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"no settings":    {"name": "a"},
		"no languages":   {"settings": map[string]any{"thresholds": map[string]any{"incomprehensionCount": int64(3)}}},
		"empty language": {"settings": map[string]any{"languageCodes": []string{}}},
	} {
		f := &fakeAppLanguages{settings: createdEnglishOnly()}
		if _, err := settle(t, f, body); err != nil || f.patches != 0 {
			t.Errorf("%s: err=%v patches=%d", name, err, f.patches)
		}
	}
}

// jsonObject exists so a request fragment (int64, []string) compares equal to a decoded response
// (float64, []any).
func TestJSONObjectNormalizesToDecodedShapes(t *testing.T) {
	got, err := jsonObject(map[string]any{"conversationTTL": int64(300), "languageCodes": []string{"en-US"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"conversationTTL": 300.0, "languageCodes": []any{"en-US"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

// The drift warning compared int64 against the server's float64, so every application that set an
// integer setting warned "changed outside Terraform" on every refresh.
func TestTypedSettingsDrift_IntegerSettingsAreNotDrift(t *testing.T) {
	m := &applicationModel{Settings: &applicationSettingsModel{
		LanguageCodes:   []types.String{types.StringValue("en-US")},
		ConversationTTL: types.Int64Value(300),
	}}
	server := map[string]any{"languageCodes": []any{"en-US"}, "conversationTTL": 300.0}
	var diags diag.Diagnostics
	warnOnTypedSettingsDrift(m, server, &diags)
	if diags.WarningsCount() != 0 {
		t.Errorf("in-sync settings must not warn, got %v", diags)
	}
	server["languageCodes"] = []any{}
	warnOnTypedSettingsDrift(m, server, &diags)
	if diags.WarningsCount() != 1 || !strings.Contains(diags[0].Detail(), "languageCodes") {
		t.Errorf("a real language drift must still warn and name the key, got %v", diags)
	}
}

// Without UseStateForUnknown the id plans as unknown on any update, and every build and
// deployment (application_id RequiresReplace) is replaced by an ordinary application edit.
func TestApplicationIDKeepsStateOnUpdate(t *testing.T) {
	var resp resource.SchemaResponse
	(&applicationResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resp)
	id, ok := resp.Schema.Attributes["id"].(schema.StringAttribute)
	if !ok {
		t.Fatal("acxd_application has no string id attribute")
	}
	want := stringplanmodifier.UseStateForUnknown().Description(context.Background())
	found := false
	for _, pm := range id.PlanModifiers {
		if pm.Description(context.Background()) == want {
			found = true
		}
	}
	if !found {
		t.Error("acxd_application.id must carry UseStateForUnknown")
	}
}
