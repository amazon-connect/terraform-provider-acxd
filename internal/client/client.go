// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// Package client is a thin HTTP client for the agentic CX designer (ACXD) SDK.
//
// It centralizes the two things every resource needs and that the design doc
// calls out as provider responsibilities:
//
//   - Auth and endpoint resolution: every /sdk/… call carries x-api-key and
//     x-workspace-id, and the configured region resolves the gateway base URL unless an
//     explicit endpoint override is given.
//   - Write-time normalization, so a configuration can stay clean: strip the non-standard
//     `isSensitive` schema keyword, which the runtime schema validator rejects, and ensure every
//     flow node carries messages:[] and modalities:{} and every message a messageId.
//
// The client is hand-written. If the resource schemas are ever generated from the Smithy model,
// the normalization and auth logic here is the part that survives either way.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Retry / timeout policy. Tunable in one place; the values are sized for an
// interactive `terraform apply` — a few seconds of recovery from a throttle or a
// gateway blip, never minutes of a silently hung provider.
const (
	// DefaultTimeout bounds a single HTTP attempt (not the whole retry loop).
	DefaultTimeout = 60 * time.Second

	maxAttempts    = 4                      // 1 initial + up to 3 retries
	initialBackoff = 500 * time.Millisecond // doubled per retry
	maxBackoff     = 5 * time.Second        // per-retry ceiling
	maxTotalWait   = 30 * time.Second       // cumulative sleep ceiling across retries
	// throttleBackoff is the base wait after a 429 that names no Retry-After, doubled per retry and
	// capped at maxBackoff. The service's 429 names none, and under load one took up to 8.3 seconds
	// to clear, measured with reads of flows and slot types 80 at a time; initialBackoff's waits add
	// up to 3.5 seconds at most. See backoff.
	throttleBackoff = 2 * time.Second
	// maxConflictAttempts replaces maxAttempts for the "modified concurrently" 409, because the writes
	// it collides with are this same apply's: Terraform sends ten at a time, and each retry can meet
	// the next ones. Measured ten wide, as many as 8 of 20 writes of one type got it and the worst
	// took three attempts.
	maxConflictAttempts = 6
	// maxRetryAfter clamps a hostile/absurd Retry-After. Kept at maxTotalWait/3 so
	// a clamped Retry-After can still be honored on every allowed retry instead of
	// instantly blowing the total-wait budget and degrading to zero retries.
	maxRetryAfter = maxTotalWait / (maxAttempts - 1)

	// maxResponseBytes bounds a single response body. See the read in attempt() for why 64 MiB.
	maxResponseBytes = 64 << 20

	// userAgentProduct + version identify the provider so service-side support can
	// correlate a customer's requests with a provider build.
	userAgentProduct = "terraform-provider-acxd"
	defaultVersion   = "dev"
)

// endpointForRegion builds the ACXD SDK gateway URL for a region.
//
// The rule is the service's own, from its Smithy `@endpointRuleSet`:
//
//	https://api.acxd.connect.{Region}.amazonaws.com (no stage path; calls keep /sdk/...)
//
// Verified against ca-central-1: resolves, serves TLS, and answers /sdk/* with a minted
// `acxd_live_` key.
//
// A RULE RATHER THAN A TABLE OF GATEWAY IDS. A table cannot express a region-scoped production
// endpoint, and hardcoding pre-production gateway ids in a shipped artifact both leaks them and
// invites a config that names neither `region` nor `endpoint` to write somewhere unintended. A
// private stage is still reachable — that is what `endpoint` is for.
//
// NO REGION ALLOWLIST, deliberately. Validating against a list of regions ACXD is known to be in
// would be wrong the moment it launches in one more, and this provider has already been bitten twice
// by baking a moving fact into code. The shape is checked; the service rejects the rest.
//
// COMMERCIAL-PARTITION SUFFIX ONLY. The `.amazonaws.com` suffix is right for the aws partition and for
// GovCloud, but not for China (`.amazonaws.com.cn`) or the isolated partitions, whose names
// nonetheless pass regionShape. Deriving a commercial-namespace host for those would send the
// non-expiring token across a partition boundary, so this refuses to derive one (see
// derivedEndpointError) and the caller asks for an explicit `endpoint` instead. The check lives HERE,
// not at the call site, so no caller can derive a host without it. Found by the CSE security scan
// (SEC-E86BF1D5F53F4DD184AB4D5847B85FA1).
func endpointForRegion(region string) (string, error) {
	if err := derivedEndpointError(region); err != nil {
		return "", err
	}
	return "https://api.acxd.connect." + region + ".amazonaws.com", nil
}

// otherSuffixPartitionPrefixes are region-name prefixes of partitions whose endpoints do NOT end in
// `.amazonaws.com`. A partition-level fact, not a list of where ACXD runs, so it does not go stale
// when the service launches in another region.
var otherSuffixPartitionPrefixes = []string{"cn-", "us-iso-", "us-isob-", "us-isof-", "eu-isoe-"}

// derivedEndpointError refuses to derive an endpoint for a region whose partition uses a different
// DNS suffix. An explicit `endpoint` is never affected.
func derivedEndpointError(region string) error {
	for _, p := range otherSuffixPartitionPrefixes {
		if strings.HasPrefix(region, p) {
			return fmt.Errorf("region %q is in a partition whose endpoints do not end in .amazonaws.com, "+
				"so the provider will not derive one for it (that would send the API token to the wrong "+
				"partition's namespace). Set `endpoint` explicitly", region)
		}
	}
	return nil
}

// regionShape is the AWS region form: two letters, one or more hyphenated words, a digit.
// e.g. us-east-1, ca-central-1, ap-southeast-3, us-gov-west-1.
var regionShape = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d+$`)

// ValidateRegion reports whether a region is shaped like an AWS region name. It does NOT check that
// ACXD is available there — only the service can answer that, and it does, with a clear failure.
func ValidateRegion(region string) error {
	if region == "" {
		return fmt.Errorf("region is empty")
	}
	if !regionShape.MatchString(region) {
		return fmt.Errorf("%q is not shaped like an AWS region (want e.g. ca-central-1, us-east-1)", region)
	}
	return nil
}

// Client talks to one workspace: one provider instance, one workspace.
type Client struct {
	http        *http.Client
	baseURL     string
	apiToken    string
	workspaceID string
	userAgent   string

	// region is retained beyond resolving baseURL because it is the one piece of connection
	// context worth reporting back: a token belongs to exactly one Amazon Connect instance in one
	// region, and presenting it to another region's gateway returns a bare 401 that looks
	// identical to a bad token. Exposed via Region() so a diagnostic can name what was configured.
	region string

	// wait is the retry sleep, injectable so unit tests can assert the computed
	// backoff without actually sleeping.
	wait func(context.Context, time.Duration) error
}

// Region reports the region this client targets, or "" when an explicit `endpoint` was supplied
// instead (in which case the region is whatever that URL points at, and the provider does not guess).
func (c *Client) Region() string { return c.region }

// WorkspaceID reports the workspace this client scopes requests to, "" if none was configured.
// Resources record the effective value in state, so a config that omits `workspace_id` still shows
// which workspace the object actually lives in.
func (c *Client) WorkspaceID() string { return c.workspaceID }

// HasAPIToken reports whether a token was configured. It never exposes the token itself.
func (c *Client) HasAPIToken() bool { return c.apiToken != "" }

// ForWorkspace returns a client identical to c but scoped to a different workspace, so one provider
// instance can address several. It is what makes a single apply able to create a workspace and
// populate it: the workspace becomes an ordinary dependency edge instead of provider configuration.
//
// The copy is SHALLOW ON PURPOSE. `http` is a pointer and stays shared, which is what we want —
// cloning it per resource would discard the connection pool and open a fresh TLS handshake for every
// request. Nothing else in Client is mutable (no mutex, no counters; the create rate limiter lives
// in the provider package as one package-level mutex, so it is unaffected by cloning), which is the
// property that makes copying safe. Anyone adding mutable state to Client must revisit this.
//
// Returns c unchanged when the target is empty or already current, so the common path allocates
// nothing.
func (c *Client) ForWorkspace(id string) *Client {
	if id == "" || id == c.workspaceID {
		return c
	}
	cp := *c
	cp.workspaceID = id
	return &cp
}

// Config is the resolved provider configuration.
type Config struct {
	Region      string // AWS region of the Connect instance; resolves the GA gateway URL
	Endpoint    string // explicit override; wins over Region
	APIToken    string
	WorkspaceID string
	Version     string        // provider build version, for User-Agent; defaults to "dev"
	Timeout     time.Duration // per-attempt HTTP timeout; defaults to DefaultTimeout
}

// ValidateEndpoint reports why s is unusable as an SDK gateway base URL, or nil if it is
// usable. Exported because the endpoint reaches the provider by two paths that have to
// agree on the rule: the `endpoint` attribute, checked at plan time where the diagnostic
// can point at the offending line, and ACXD_SDK_URL, which never passes through the schema
// at all and so can only be caught here.
//
// Two failures motivate it. A scheme-less "acxd.example.com" used to configure fine and
// die at the first request with net/http's `unsupported protocol scheme ""`, which names
// neither `endpoint` nor the provider block. And an endpoint that is present but EMPTY was
// indistinguishable from an absent one: `endpoint = var.prod_endpoint` with an empty
// variable fell through to a stage table whose default was pre-production, so a provider written
// for prod talked to pre-prod with no error and no warning. That table is gone; the empty-string
// rejection that the incident produced is not, because `region = ""` would fail the same way.
func ValidateEndpoint(s string) error {
	fault := endpointFault(s)
	if fault == "" {
		return nil
	}
	return fmt.Errorf("%s. %s", fault, endpointHint())
}

// endpointFault describes in one clause why s cannot be a base URL, or returns "" when it
// can. Split from ValidateEndpoint so every fault gets the same hint appended.
func endpointFault(s string) string {
	switch {
	case s == "":
		return "`endpoint` is set to an empty string, which does not mean unset: omit the " +
			"attribute (or set it to null) to resolve the endpoint from `region` instead"
	case strings.TrimSpace(s) == "":
		return fmt.Sprintf("`endpoint` %q contains only whitespace", s)
	case s != strings.TrimSpace(s):
		// url.Parse's own complaint here is "first path segment in URL cannot contain
		// colon", which sends the reader looking at the wrong part of the string.
		return fmt.Sprintf("`endpoint` %q has leading or trailing whitespace", s)
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Sprintf("`endpoint` %q is not a valid URL: %v", s, err)
	}
	switch {
	case u.Scheme == "":
		return fmt.Sprintf("`endpoint` %q is not an absolute URL: it has no http:// or https:// scheme", s)
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Sprintf("`endpoint` %q has scheme %q; only http and https are supported", s, u.Scheme)
	case u.Host == "":
		return fmt.Sprintf("`endpoint` %q has no host", s)
	case u.Scheme == "http" && !isLoopbackHost(u.Hostname()):
		// CLEARTEXT WOULD PUBLISH THE CREDENTIAL. `http` exists here for exactly one reason — a test
		// pointing at an httptest server on loopback — and that reason was documented while nothing
		// enforced it. Every request carries `x-api-key`, the ACXD token is a bearer credential, and
		// it DOES NOT EXPIRE: a single `http://` request to a routable host puts a permanent
		// credential on the wire, and a leak has to be rotated rather than waited out. The realistic
		// trigger is not an attacker but a typo, or an ACXD_SDK_URL copied from a proxy example —
		// neither of which used to produce any warning at all.
		return fmt.Sprintf("`endpoint` %q uses http:// to a non-loopback host, which would send the "+
			"API token in cleartext. Use https://. Plain http is accepted only for 127.0.0.1, [::1] "+
			"or localhost, where it exists so a test can point at a local server", s)
	}
	return ""
}

// isLoopbackHost reports whether a URL hostname is the local machine.
//
// Uses net.ParseIP rather than a string compare so the whole 127.0.0.0/8 block and every spelling of
// IPv6 loopback are covered — `127.0.0.1`, `127.0.0.53`, `::1`, `0:0:0:0:0:0:0:1` — instead of only
// the two forms someone thought to list. `localhost` is accepted by name because that is what a test
// URL usually says; it resolves to loopback by convention and, unlike an arbitrary hostname, cannot be
// pointed at a remote host without editing the machine's own resolver.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// endpointHint spells out the shape an endpoint must have. Shared by the plan-time
// diagnostic, New's backstop and the no-built-in-endpoint error so the three cannot
// describe different shapes; stagePath is the example's trailing stage segment, which is
// part of the base URL and is the next thing to get wrong after the scheme.
func endpointHint() string {
	return "Set `region` (env ACXD_REGION) to the region your Amazon Connect instance is in — the " +
		"gateway is https://api.acxd.connect.<region>.amazonaws.com — or, to reach a private stage, " +
		"set `endpoint` (env ACXD_SDK_URL) to a full base URL including any stage path."
}

// missingCredential builds the error for a missing credential, naming both sources. It spells out the empty-string case because a present-but-empty attribute no
// longer falls back to the environment (see provider.Configure): without that sentence,
// `api_token = ""` produces an error that reads as a lie when ACXD_SDK_API_TOKEN is set.
func missingCredential(attr, env string) error {
	return fmt.Errorf("%s is required: set `%s` in the provider block, or %s in the environment. "+
		"An explicit `%s = \"\"` counts as supplied-and-empty and does not fall back to %s — omit "+
		"the attribute (or set it to null) for that", attr, attr, env, attr, env)
}

// New builds a Client, resolving the base URL from Endpoint or Stage.
func New(c Config) (*Client, error) {
	// An empty Endpoint here genuinely means "not supplied": the provider rejects a
	// present-but-empty `endpoint` attribute before calling this, and an ACXD_SDK_URL exported
	// as the empty string is indistinguishable from an unset one. Anything non-empty must
	// survive ValidateEndpoint, because this is the only check ACXD_SDK_URL passes through.
	base := c.Endpoint
	if base != "" {
		if err := ValidateEndpoint(base); err != nil {
			return nil, err
		}
		base = strings.TrimRight(base, "/")
	} else {
		if c.Region == "" {
			return nil, fmt.Errorf("neither `region` nor `endpoint` is set: one is required. %s",
				endpointHint())
		}
		if err := ValidateRegion(c.Region); err != nil {
			return nil, fmt.Errorf("invalid region: %w. %s", err, endpointHint())
		}
		derived, err := endpointForRegion(c.Region)
		if err != nil {
			return nil, err
		}
		base = derived
	}
	// NO APIToken CHECK HERE EITHER, for a similar reason. Terraform configures the provider whenever
	// a module uses it, even at `count = 0` with nothing in state, so a check here made such a plan
	// fail with nothing to call. Do() fails closed instead, before any request is sent.
	//
	// NO WorkspaceID CHECK HERE, DELIBERATELY. It used to be required, and requiring it made a
	// one-apply workflow impossible: `workspace_id` in the provider block cannot reference an
	// acxd_workspace created in the same run, because Terraform forbids provider configuration
	// that depends on a managed resource's computed attribute. Resources now carry their own
	// optional `workspace_id`, so a provider with none is legitimate as long as every resource
	// supplies one. Do() below fails closed for the case where neither does.
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	version := c.Version
	if version == "" {
		version = defaultVersion
	}
	return &Client{
		http: &http.Client{
			Timeout:   timeout,
			Transport: newTransport(),
			// NEVER FOLLOW A REDIRECT. net/http copies the original headers to the redirect target,
			// custom ones included, even across hosts: it strips only Authorization,
			// WWW-Authenticate and Cookie. So following a 3xx would send x-api-key to whatever host
			// the Location names. The SDK API never redirects, so the 3xx is returned as-is and
			// attempt() turns it into an error that names the target. Pinned by redirect_test.go.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		baseURL:     base,
		apiToken:    c.APIToken,
		workspaceID: c.WorkspaceID,
		region:      c.Region,
		userAgent:   fmt.Sprintf("%s/%s (%s; %s)", userAgentProduct, version, runtime.GOOS, runtime.Version()),
		wait:        sleepCtx,
	}, nil
}

// newTransport is Go's default transport with the TLS floor made explicit: TLS 1.2 is the
// minimum, so a server or a man-in-the-middle offering TLS 1.0 or 1.1 is refused. Go's client
// default is already 1.2, but a default is not a decision, and this pins it against a future
// change or a GODEBUG override. Everything else is the default: cloning keeps proxy-from-
// environment, HTTP/2 and the system trust store. No InsecureSkipVerify, no pinning, no custom
// cipher suites. Pinned by tls_test.go.
func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return t
}

// Response carries the decoded body + status for callers that need to branch on it.
type Response struct {
	Status int
	Body   map[string]any
	Raw    []byte

	// header is kept unexported: the retry loop needs Retry-After, but response
	// headers are not part of the contract resources code against. RetryAfter is
	// the one value read from them that is.
	header http.Header
}

// RetryAfter is the response's Retry-After, parsed and clamped exactly as Do's own
// retry loop uses it, for a caller that retries a request Do will not replay (a
// POST). False when the response carries none, or one that does not parse.
func (r *Response) RetryAfter() (time.Duration, bool) { return retryAfter(r) }

// Do issues a /sdk/… request. path is the portion after the stage base
// (e.g. "/sdk/flows"); body is marshaled if non-nil.
//
// Transient failures (429, 5xx, network errors) are retried with exponential
// backoff + jitter, but ONLY for idempotent methods — see isIdempotent. An answer
// that says the service refused the request is retried for every method — see
// isRefused.
// The returned Response/error contract is unchanged: a >=400 status yields both a
// populated *Response and an error, so callers can still branch on res.Status
// (the adopt-by-name-on-5xx recovery in resource_application.go depends on that).
func (c *Client) Do(ctx context.Context, method, path string, body any) (*Response, error) {
	return c.do(ctx, method, path, body, true)
}

// DoOnce is Do without any retry, for a caller that does its own: acxd_flow proves the id free
// before every POST and reads it after every 409, so a replay in here would skip both.
func (c *Client) DoOnce(ctx context.Context, method, path string, body any) (*Response, error) {
	return c.do(ctx, method, path, body, false)
}

func (c *Client) do(ctx context.Context, method, path string, body any, retry bool) (*Response, error) {
	// NO PRE-FLIGHT WORKSPACE CHECK. A workspace is required by workspace-scoped routes only —
	// /sdk/flows, /sdk/applications, /sdk/secrets and so on — and NOT by the team-scoped ones:
	// /sdk/workspaces, /sdk/team, /sdk/users, /sdk/programmatic-users and /sdk/roles all answer with
	// an api key alone. Refusing to send without a workspace made every one of those unreachable,
	// including CreateWorkspace, which is what a caller needs before they have any workspace at all.
	//
	// The SERVICE decides which routes need it, not a list here. That list would be wrong the
	// moment the service exempts one more route, and this provider has been bitten by baking a
	// moving fact into code before. What the client owes the caller is a good message when the
	// service does refuse, which missingWorkspaceError below provides.

	// The token IS checked here: every route needs it, so a request without one is never sent.
	if c.apiToken == "" {
		return nil, missingCredential("api_token", "ACXD_SDK_API_TOKEN")
	}

	// Refuse a path that does not address what the caller thinks it does. See checkPath.
	if err := checkPath(path); err != nil {
		return nil, err
	}

	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		payload = b
	}

	idempotent := isIdempotent(method)
	var totalWait time.Duration
	var out *Response
	var err error

	for attempt := 1; ; attempt++ {
		out, err = c.attempt(ctx, method, path, payload, attempt)

		// A caller whose context has ended is going away, whatever the attempt's own error says.
		if !retry || ctx.Err() != nil || !isRefused(out) && (!idempotent || !shouldRetry(out, err)) {
			break
		}
		limit := maxAttempts
		if out.ModifiedConcurrently() {
			limit = maxConflictAttempts
		}
		if attempt >= limit {
			break
		}
		d := backoff(attempt, out)
		if totalWait+d > maxTotalWait {
			break // total-wait budget exhausted; return what we have
		}
		tflog.Debug(ctx, "acxd sdk retrying request", map[string]any{
			"method": method, "path": path, "attempt": attempt,
			"status": statusOf(out), "backoff_ms": d.Milliseconds(),
		})
		wait := c.wait
		if wait == nil { // only New sets this; don't panic if a Client is built another way
			wait = sleepCtx
		}
		if werr := wait(ctx, d); werr != nil {
			// Context canceled mid-backoff: surface the last real result/error.
			break
		}
		totalWait += d
	}
	return out, err
}

// attempt performs exactly one HTTP round trip and decodes the response.
// Only metadata is logged: bodies carry webhook shared secrets and customer PII,
// and headers carry the api token, so neither is ever emitted.
func (c *Client) attempt(ctx context.Context, method, path string, payload []byte, attempt int) (*Response, error) {
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	req.Header.Set("x-api-key", c.apiToken)
	// Omitted entirely when unset: sending an empty x-workspace-id is a different request from
	// sending none, and the team-scoped routes accept only the latter.
	if c.workspaceID != "" {
		req.Header.Set("x-workspace-id", c.workspaceID)
	}
	req.Header.Set("user-agent", c.userAgent)

	tflog.Trace(ctx, "acxd sdk request", map[string]any{
		"method": method, "path": path, "attempt": attempt,
	})

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		tflog.Debug(ctx, "acxd sdk request failed", map[string]any{
			"method": method, "path": path, "attempt": attempt,
			"duration_ms": time.Since(start).Milliseconds(),
			"error":       err.Error(),
		})
		return nil, err
	}
	// Close error is discarded on purpose: the body is read to completion right below,
	// so a late close failure tells us nothing the read did not already report.
	defer func() { _ = resp.Body.Close() }()
	// BOUNDED. An unbounded ReadAll turns whatever is on the other end of the connection into a
	// memory budget for the Terraform process, and a provider that gets OOM-killed mid-apply leaves
	// state and reality disagreeing — the expensive failure here, worse than a clear error. The
	// gateway is trusted-ish rather than trusted: it is the one thing this client talks to, but a
	// misconfigured `endpoint`, a captive-portal proxy answering with an enormous page, or a broken
	// gateway all reach this line.
	//
	// The cap is deliberately far above anything real. The largest legitimate response observed is a
	// full flow node graph, measured in tens of kilobytes; 64 MiB is three orders of magnitude of
	// headroom, so it cannot fire on a large-but-honest application. Reading cap+1 is what makes the
	// overflow detectable rather than a silent truncation that would surface as a JSON parse error
	// naming the wrong problem.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s: reading response: %w", method, path, err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("%s %s: response exceeded %d bytes, which no ACXD operation "+
			"legitimately returns — refusing to buffer it. Check that `endpoint` names the SDK "+
			"gateway and not a proxy or web page", method, path, maxResponseBytes)
	}
	dur := time.Since(start)

	out := &Response{Status: resp.StatusCode, Raw: raw, header: resp.Header}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.Body) // best-effort; some ops return non-object bodies
	}
	tflog.Debug(ctx, "acxd sdk response", map[string]any{
		"method": method, "path": path, "attempt": attempt,
		"status": resp.StatusCode, "duration_ms": dur.Milliseconds(),
		"bytes": len(raw),
	})
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return out, fmt.Errorf("%s %s → %d: refusing to follow a redirect to %q, because the API "+
			"token would be sent there. The SDK gateway does not redirect: check that `endpoint` "+
			"(env ACXD_SDK_URL) names the gateway itself, not a proxy or a web page",
			method, path, resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.StatusCode >= 400 {
		// The service's own words for a missing workspace are "Missing required header:
		// x-workspace-id", which reads like an SDK defect rather than a missing argument. Say what
		// the caller has to do instead — this is the diagnostic the removed pre-flight existed for,
		// now driven by the service rather than by a guess about which routes need a workspace.
		if resp.StatusCode == 400 && c.workspaceID == "" && strings.Contains(string(raw), "x-workspace-id") {
			return out, fmt.Errorf("%s %s needs a workspace: set `workspace_id` on the resource, or "+
				"`workspace_id` in the provider block (env ACXD_WORKSPACE_ID) as the default for "+
				"resources that omit it. A resource-level value wins over the provider's, which is "+
				"how one configuration can span several workspaces. (Team-scoped resources — "+
				"workspaces, roles, programmatic users, team, users — need no workspace at all)",
				method, path)
		}
		return out, fmt.Errorf("%s %s → %d: %s", method, path, resp.StatusCode, truncate(redactErrorBody(raw), 400))
	}
	return out, nil
}

// isIdempotent reports whether a method may be safely replayed.
//
// POST is deliberately EXCLUDED. The ACXD SDK has a verified "500-on-success"
// bug on POST /sdk/applications (see resource_application.go): the resource is
// created and the handler still returns 500, so a blind retry produces DUPLICATE
// applications. Recovery for those is reconcile-by-name at the resource layer,
// never a transport-level replay.
func isIdempotent(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

// isRefused reports whether the service answered that it did not carry the request out, which makes
// a replay safe for every method, POST and PATCH included:
//
//	429 {"message":"Too Many Requests"}
//	409 {"__type":"ConflictException","message":"The item was modified concurrently; please retry."}
//
// Terraform's own parallel writes are enough to cause both. Measured in a sandbox workspace: of the
// creates and updates that got either, none had been stored when the items were read back, and no
// retried create left two items with one name. A 5xx says no such thing (see isIdempotent).
func isRefused(res *Response) bool {
	return res != nil && (res.Status == http.StatusTooManyRequests || res.ModifiedConcurrently())
}

// ModifiedConcurrently reports whether the response is the 409 the service gives a write it refused
// because another write was running. Any other 409 ("Flow already exists") is the service's final
// answer, and replaying the request only repeats it.
func (r *Response) ModifiedConcurrently() bool {
	if r == nil || r.Status != http.StatusConflict {
		return false
	}
	msg, _ := r.Body["message"].(string)
	if msg == "" {
		msg = string(r.Raw)
	}
	return strings.Contains(strings.ToLower(msg), "modified concurrently")
}

// shouldRetry classifies a completed attempt as transient.
func shouldRetry(res *Response, err error) bool {
	if res != nil {
		return res.Status == http.StatusTooManyRequests || res.Status >= 500
	}
	return err != nil && isTransientNetErr(err)
}

// isTransientNetErr matches connection-level failures worth replaying: timeouts,
// refused/reset connections, unreachable hosts, temporary DNS failures, and a
// connection closed mid-response.
//
// Deliberately an ALLOWLIST rather than a bare net.Error check: http.Client wraps
// everything in *url.Error, which itself satisfies net.Error, so matching the
// interface would replay permanently-broken cases (bad TLS chain, unsupported
// scheme) three extra times for nothing.
// A context cancellation is never transient — Terraform is going away.
//
// A deadline is transient only when it is this client's own per-attempt Timeout. http.Client
// reports that as a *url.Error that matches context.DeadlineExceeded ("context deadline exceeded
// (Client.Timeout exceeded while awaiting headers)"), so treating every DeadlineExceeded as final
// left a read the service had held for the full Timeout unretried, and Terraform's refresh failed
// on it. A deadline the caller's context set is caught before this in Do, which stops once ctx has
// ended, and a bare DeadlineExceeded that did not come through the transport is never transient.
func isTransientNetErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		var uerr *url.Error
		return errors.As(err, &uerr) && uerr.Timeout()
	}
	for _, se := range []syscall.Errno{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EPIPE,
		syscall.EHOSTUNREACH, syscall.ENETUNREACH, syscall.ETIMEDOUT,
	} {
		if errors.Is(err, se) {
			return true
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTemporary || dnsErr.IsTimeout
	}
	var nerr net.Error
	return errors.As(err, &nerr) && nerr.Timeout()
}

// backoff returns the sleep before the next attempt: Retry-After if the service
// supplied one; after a 429 without one, throttleBackoff × 2^(attempt-1), capped,
// with the upper half jittered; else exponential (initialBackoff × 2^(attempt-1),
// capped) with full jitter to avoid synchronizing parallel resource operations.
func backoff(attempt int, res *Response) time.Duration {
	if d, ok := retryAfter(res); ok {
		return d
	}
	if res != nil && res.Status == http.StatusTooManyRequests {
		// A throttle, not a blip: wait at least half the ceiling, so three retries cover 5.5 to 11
		// seconds rather than 0.35 to 3.5, and still jitter, so throttled requests do not return
		// together.
		d := throttleBackoff << (attempt - 1)
		if d > maxBackoff || d <= 0 {
			d = maxBackoff
		}
		// #nosec G404 -- retry jitter, not a secret; rationale below.
		return d/2 + mathrand.N(d-d/2+1)
	}
	d := initialBackoff << (attempt - 1)
	if d > maxBackoff || d <= 0 { // <=0 guards shift overflow
		d = maxBackoff
	}
	// Full jitter, floored at a tenth so we always yield the CPU meaningfully.
	//
	// math/rand rather than crypto/rand is deliberate, and gosec flags it (G404) on every scan.
	// The value is a retry delay: its only job is to desynchronise concurrent retries so they do
	// not re-collide. Nothing about it is a secret, it is never used as a token, key, nonce or
	// identifier, and predicting it grants nothing — a caller who knows the delay learns only when
	// this process will retry a request it is already entitled to make. crypto/rand here would add
	// a syscall per retry and buy no security property.
	// #nosec G404 -- retry jitter, not a secret; rationale above.
	return d/10 + mathrand.N(d-d/10+1)
}

// retryAfter parses the Retry-After header (delta-seconds or HTTP-date), clamped
// so a bad value can't stall an apply.
func retryAfter(res *Response) (time.Duration, bool) {
	if res == nil || res.header == nil {
		return 0, false
	}
	v := strings.TrimSpace(res.header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	var d time.Duration
	if secs, err := strconv.Atoi(v); err == nil {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
	} else {
		return 0, false
	}
	if d < 0 {
		d = 0
	}
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d, true
}

func statusOf(res *Response) int {
	if res == nil {
		return 0
	}
	return res.Status
}

// sleepCtx sleeps d unless ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// redactErrorBody returns an error response's body for quoting in an error message, with the value of
// any field whose name marks a credential replaced. The ACXD API returns no secret or header value on
// a successful read, and no error response has been seen to echo one, but the quoted body reaches
// terminals, CI logs and bug reports, so a field that would hold a credential is never quoted. A body
// that is not JSON is quoted as it is. Found by the CSE security scan.
func redactErrorBody(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	if !redactCredentialFields(v) {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// redactCredentialFields replaces, in place, the value of every field named like a credential, and
// reports whether it replaced any.
func redactCredentialFields(v any) bool {
	changed := false
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if isCredentialField(k) {
				if child != nil {
					t[k] = "[redacted]"
					changed = true
				}
				continue
			}
			if redactCredentialFields(child) {
				changed = true
			}
		}
	case []any:
		for _, child := range t {
			if redactCredentialFields(child) {
				changed = true
			}
		}
	}
	return changed
}

// isCredentialField matches field names that hold a credential or a secret's value: apiKey,
// x-api-key, token, secret, password, authorization and value (the field secrets and webhook headers
// carry their values in).
func isCredentialField(name string) bool {
	n := strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
	switch n {
	case "value", "authorization", "password":
		return true
	}
	for _, part := range []string{"apikey", "token", "secret"} {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- Write-time normalizers ------------------------------------

// NormalizeNodes ensures every flow node in a UUID→node map carries the fields
// the SDK flow validator requires:
// - messages: [] present on every node (i18n build step iterates node.messages)
// - modalities: {} present
// - metadata: {} and canvasMetadata: {} present — the flow validator rejects a
// node missing these with the opaque "nodes is not in the expected format"
// (verified live against the service: a node with only type/childNodes/messages 400s;
// every known-good node carries metadata + modalities + canvasMetadata).
// - nodeId present (mirror the map key when absent)
// - every message has a messageId (else the same 400, and it leaves an
// empty-shell flow)
//
// It also remaps non-UUID node keys to UUIDs: the flow validator requires every
// node id to be a UUIDv4 (a friendly key like "start-node" 400s with the same
// opaque "nodes is not in the expected format" — verified live against the service).
// Keys, each node's nodeId, and every childNodes[].nodeId reference are rewritten
// consistently so a customer can author readable ids and still get a valid flow.
//
// It returns a NEW map (keys may change); callers should use the return value.
func NormalizeNodes(nodes map[string]any) map[string]any {
	// Build a stable old-key → uuid remap for any non-UUID key.
	remap := map[string]string{}
	for id := range nodes {
		if !isUUID(id) {
			remap[id] = newUUID()
		}
	}
	rekey := func(id string) string {
		if u, ok := remap[id]; ok {
			return u
		}
		return id
	}

	out := make(map[string]any, len(nodes))
	for id, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			out[rekey(id)] = n
			continue
		}
		// rewrite childNodes[].nodeId references through the remap
		if kids, ok := node["childNodes"].([]any); ok {
			for _, k := range kids {
				if kid, ok := k.(map[string]any); ok {
					if ref, ok := kid["nodeId"].(string); ok {
						kid["nodeId"] = rekey(ref)
					}
				}
			}
		}
		node["nodeId"] = rekey(id)
		msgs, ok := node["messages"].([]any)
		if !ok {
			msgs = []any{}
		}
		for i, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if _, has := msg["messageId"]; !has {
				msg["messageId"] = newUUID()
			}
			if _, has := msg["metadata"]; !has {
				msg["metadata"] = map[string]any{"alternatePhrasings": []any{}}
			}
			msgs[i] = msg
		}
		node["messages"] = msgs
		if _, has := node["modalities"]; !has {
			node["modalities"] = map[string]any{}
		}
		if _, has := node["metadata"]; !has {
			node["metadata"] = map[string]any{"stateModifications": []any{}}
		}
		if _, has := node["canvasMetadata"]; !has {
			node["canvasMetadata"] = map[string]any{}
		}
		out[rekey(id)] = node
	}
	return out
}

// isUUID reports whether s is a canonical 8-4-4-4-12 hex UUID.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !isHexDigit(c) {
			return false
		}
	}
	return true
}

// isHexDigit reports whether c is a hex digit in either case. Named rather than
// inlined so isUUID reads as a single negation: inlined it is a negated three-way
// range test, which is easy to invert wrongly when someone edits it.
func isHexDigit(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// newUUID returns a RFC-4122 v4 UUID without pulling a dependency.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// checkPath refuses a request whose path does not address what the caller meant.
//
// WHY THIS EXISTS. Every resource builds an item path by concatenation — `"/sdk/flows/" + id` — and
// the client then does `c.baseURL + path` with no escaping at all. That is fine for the ids the
// service hands out, which are UUIDs, and unsafe for anything else. Probed against a loopback server
// rather than reasoned about:
//
//	id = "../team"          -> DELETE /sdk/flows/../team      (a different route, once a gateway normalizes it)
//	id = "x?injected=1"     -> DELETE /sdk/flows/x?injected=1 (deletes flow "x", not the one named)
//	id = "x#frag"           -> DELETE /sdk/flows/x            (same, silently)
//	id = "x%2F..%2Fteam"    -> DELETE /sdk/flows/x/../team    (pre-encoding does NOT protect: parsing decodes %2F)
//	id = ""                 -> DELETE /sdk/flows/             (the COLLECTION, not an item)
//
// The last one is the reason this is a guard rather than a note. An id that arrives empty — from a
// Computed value that never resolved, a degraded read, a hand-edited state file — turns a
// delete-one-flow into a request against the collection. Whether the service treats that as
// "delete all" is not something this provider should be finding out. Cheap to refuse, catastrophic to
// get wrong.
//
// NOT AN EXPLOITABLE VULNERABILITY, stated plainly so nobody over-reads it: ids normally come from
// the service or from a resource reference, so hostile input means an operator wrote it into their own
// configuration, or a variable / remote state / data source fed it in. This is defense in depth, and
// it closes a class the scanners cannot see — neither gosec nor govulncheck models URL construction.
//
// CRLF NEEDS NO CHECK HERE: net/http rejects a request line containing control characters outright, so
// header injection through an id is already impossible. Verified in the probe test.
//
// WHAT IS DELIBERATELY STILL ALLOWED: a `/` inside an id. `acxd_knowledge_base_document.document_id`
// is an S3 object key and legitimately contains slashes (`manuals/2026/policy.pdf`), so escaping path
// separators wholesale would break a working resource. Only traversal and empty segments are refused,
// which leaves that case working.
func checkPath(path string) error {
	if path == "" || path[0] != '/' {
		return fmt.Errorf("request path %q must be absolute: this is a bug in the provider, "+
			"not something a configuration can cause", path)
	}
	// Split the query off first: a `?` the CALLER added is legitimate (the build-diff read sends
	// previousBuildIdentifier), while one arriving inside an id is what silently retargets a request.
	// Only the path half is checked, and a fragment is never legitimate in a request target.
	p, query, hasQuery := strings.Cut(path, "?")
	if strings.Contains(path, "#") {
		return fmt.Errorf("request path %q contains a fragment (#), which cannot address a resource — "+
			"an id holding a `#` would silently truncate the path and act on a different record", path)
	}
	if hasQuery && strings.Contains(query, "?") {
		return fmt.Errorf("request path %q has more than one `?` — an id holding one would inject "+
			"query parameters into an unrelated request", path)
	}
	// Check the DECODED path as well as the raw one, and this is not belt-and-braces — checking only
	// the raw form is a bypass. `x%2F..%2Fteam` contains no `/` and no `..` segment as written, so a
	// raw-only check passes it; net/http then decodes %2F and the request goes out as
	// /sdk/flows/x/../team. Verified: the first version of this guard let exactly that through.
	// PathUnescape failing is not itself a rejection — a stray `%` in an S3 key is the caller's
	// problem to hear about from the service, not a traversal.
	forms := []string{p}
	if dec, err := url.PathUnescape(p); err == nil && dec != p {
		forms = append(forms, dec)
	}
	for _, form := range forms {
		for i, seg := range strings.Split(strings.TrimPrefix(form, "/"), "/") {
			switch seg {
			case "":
				return fmt.Errorf("request path %q has an empty segment at position %d, so it addresses a "+
					"collection rather than the item the caller named. Most often an id that resolved to "+
					"the empty string", path, i+1)
			case ".", "..":
				return fmt.Errorf("request path %q contains a %q segment (after percent-decoding), which "+
					"would resolve to a different route than the caller intended", path, seg)
			}
		}
	}
	return nil
}
