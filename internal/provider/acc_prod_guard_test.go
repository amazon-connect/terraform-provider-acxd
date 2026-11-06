// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

// A fail-closed guard between this test suite and a production workspace.
//
// The suite CREATES AND DESTROYS real resources, and the sweepers DELETE every record whose name
// begins with `zzprobe`. Both read their target from the environment. So a shell that happens to
// hold production credentials — the ordinary state of a shell that just ran a `terraform apply`
// against prod — is one `make testacc` or one `-sweep=` flag away from mutating it. Nothing in the
// tree prevented that before this file.
//
// WHY AN ALLOWLIST RATHER THAN LOOKING FOR "prod". The obvious guard is to refuse when the stage
// or endpoint contains "prod", and it fails open on the real thing. The production ACXD gateway is
//
//	https://api.acxd.connect.ca-central-1.amazonaws.com
//
// (verified: resolves, serves TLS, answers /sdk/* with our API key). The word
// "prod" does not appear in it anywhere. A substring check would wave it straight through, which is
// worse than no guard at all because it reads like protection.
//
// So this inverts the test: mutation is permitted only against a gateway KNOWN to be non-production.
// Anything unrecognised is treated as production and refused. That is the same "assume production
// when uncertain" rule we apply to AWS credentials, and it means a future stage, region or cell we
// have never heard of is refused by default rather than discovered the hard way.
//
// The escape hatch is deliberately verbose and single-purpose: ACXD_ALLOW_PROD_MUTATION=1. It is not
// something a shell acquires by accident, and every use is announced in the test log.

// accProdOptIn is the only way to mutate an unrecognised (assumed-production) target.
const accProdOptIn = "ACXD_ALLOW_PROD_MUTATION"

// accKnownNonProdHosts are the API Gateway ids known NOT to be production, read from the
// environment rather than written here.
//
// TWO REASONS IT IS NOT A LITERAL LIST ANY MORE. It used to name the two pre-production gateways ids, and
// (1) those are pre-production identifiers that have no business shipping in a public provider — the
// same reason they were removed from internal/client — and (2) an empty allowlist is the SAFE
// default: with nothing listed, every target is treated as production and refused unless the operator
// opts in. Hardcoding ids made the suite convenient for two gateways and silent about all others.
//
// Ids rather than full URLs, so a stage-path or scheme difference cannot defeat the match.
//
//	export ACXD_NONPROD_GATEWAY_IDS=abc123xyz,def456uvw
func accKnownNonProdHosts() []string {
	raw := strings.TrimSpace(os.Getenv("ACXD_NONPROD_GATEWAY_IDS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// accMutationTarget describes where a mutating test or sweep would actually write.
type accMutationTarget struct {
	endpoint string // ACXD_SDK_URL, "" when unset
	region   string // ACXD_REGION, "" when unset
}

func accCurrentTarget() accMutationTarget {
	return accMutationTarget{
		endpoint: strings.TrimSpace(os.Getenv("ACXD_SDK_URL")),
		region:   strings.TrimSpace(os.Getenv("ACXD_REGION")),
	}
}

// safeToMutate reports whether this target is a KNOWN non-production gateway, and why not when it
// is not. An explicit endpoint wins over stage, exactly as client.New resolves it — checking stage
// first would let `stage=the service` launder a prod endpoint override.
func (t accMutationTarget) safeToMutate() (bool, string) {
	// NO ENDPOINT OVERRIDE MEANS PRODUCTION, FULL STOP. A region resolves to
	// https://api.acxd.connect.<region>.amazonaws.com, which is the GA gateway — there is no
	// non-production region endpoint, so there is nothing to allowlist here.
	//
	// This is stricter than the guard it replaces, which permitted mutation whenever the stage was
	// a pre-production gateway and treated an UNSET stage as safe because the provider's default was the service. That
	// default is gone: an unset target now fails closed in client.New. Treating "no override" as
	// production is the only reading that stays correct as regions are added.
	if t.endpoint == "" {
		where := "region " + t.region
		if t.region == "" {
			where = "no region (the client will refuse to build)"
		}
		return false, "no `endpoint` override is set, so the target is the GA gateway for " + where +
			" — api.acxd.connect.<region>.amazonaws.com IS production. Set ACXD_SDK_URL to a " +
			"non-production gateway, or opt in explicitly with " + accProdOptIn + "=1"
	}
	u, err := url.Parse(t.endpoint)
	if err != nil || u.Host == "" {
		return false, "endpoint " + t.endpoint + " is not a parseable absolute URL, so its environment cannot be established"
	}
	known := accKnownNonProdHosts()
	for _, id := range known {
		if strings.Contains(u.Host, id) {
			return true, ""
		}
	}
	listed := strings.Join(known, ", ")
	if listed == "" {
		listed = "(none — set ACXD_NONPROD_GATEWAY_IDS to declare them)"
	}
	return false, "endpoint host " + u.Host + " is not a known non-production gateway. " +
		"Known non-production gateway ids: " + listed +
		". Note the production gateway contains no \"prod\" in its hostname, which is why this " +
		"guard allowlists rather than pattern-matches"
}

// refuseProdMutation aborts a mutating acceptance test unless the target is known non-production.
// Called from testAccPreCheck, so every acceptance test inherits it without opting in.
func refuseProdMutation(t *testing.T) {
	t.Helper()
	target := accCurrentTarget()
	if ok, _ := target.safeToMutate(); ok {
		return
	}
	if os.Getenv(accProdOptIn) == "1" {
		t.Logf("WARNING: %s=1 — mutating an unrecognised (assumed production) target. "+
			"endpoint=%q region=%q", accProdOptIn, target.endpoint, target.region)
		return
	}
	_, why := target.safeToMutate()
	t.Fatalf("refusing to run a MUTATING acceptance test against this target: %s.\n"+
		"This suite creates and destroys real resources. If you genuinely intend to do that here, "+
		"set %s=1. Do not set it in a shell you also use for production applies.",
		why, accProdOptIn)
}

// TestAccProdGuard_RefusesUnknownTargets is the lock on the logic above. It runs without
// credentials, so the guard is verified on every `go test` rather than only when someone points the
// suite somewhere dangerous.
func TestAccProdGuard_RefusesUnknownTargets(t *testing.T) {
	cases := []struct {
		name     string
		target   accMutationTarget
		env      string // ACXD_NONPROD_GATEWAY_IDS for this case
		wantSafe bool
		why      string
	}{{
		name:     "the real production gateway, which contains no \"prod\"",
		target:   accMutationTarget{endpoint: "https://api.acxd.connect.ca-central-1.amazonaws.com"},
		wantSafe: false,
		why:      "this is the case a substring check for \"prod\" would wave through",
	}, {
		name:     "an allowlisted gateway id, declared in the environment",
		target:   accMutationTarget{endpoint: "https://zzfakenonprod.execute-api.us-west-2.amazonaws.com/x"},
		env:      "zzfakenonprod",
		wantSafe: true,
	}, {
		name:     "the same gateway with NOTHING allowlisted",
		target:   accMutationTarget{endpoint: "https://zzfakenonprod.execute-api.us-west-2.amazonaws.com/x"},
		wantSafe: false,
		why:      "an empty allowlist must be the safe default, not a wildcard",
	}, {
		name:     "a region alongside an endpoint does not launder it",
		target:   accMutationTarget{endpoint: "https://api.acxd.connect.ca-central-1.amazonaws.com", region: "ca-central-1"},
		wantSafe: false,
		why:      "endpoint wins in client.New, so the guard must resolve it the same way",
	}, {
		name:     "a region with no override is the GA gateway, i.e. production",
		target:   accMutationTarget{region: "ca-central-1"},
		wantSafe: false,
		why:      "there is no non-production region endpoint, so a bare region is always prod",
	}, {
		name:     "nothing set at all is refused rather than assumed safe",
		target:   accMutationTarget{},
		wantSafe: false,
		why:      "an unset target must not be treated as safe; that default is gone",
	}, {
		name:     "a future region of the production gateway",
		target:   accMutationTarget{endpoint: "https://api.acxd.connect.eu-west-1.amazonaws.com"},
		wantSafe: false,
		why:      "the allowlist must not be defeated by a region we have never seen",
	}, {
		name:     "an unparseable endpoint is refused rather than ignored",
		target:   accMutationTarget{endpoint: "not-a-url"},
		wantSafe: false,
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACXD_NONPROD_GATEWAY_IDS", tc.env)
			got, why := tc.target.safeToMutate()
			if got != tc.wantSafe {
				t.Errorf("safeToMutate() = %v, want %v (reason given: %q). %s",
					got, tc.wantSafe, why, tc.why)
			}
			if !got && why == "" {
				t.Error("refused without saying why: the diagnostic is the whole point")
			}
		})
	}
}
