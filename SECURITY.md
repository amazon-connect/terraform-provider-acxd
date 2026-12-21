# Security

## Reporting Security Issues

Amazon Web Services (AWS) is dedicated to the responsible disclosure of security vulnerabilities.

We kindly ask that you do not open a public GitHub issue to report security concerns.

Instead, please submit the issue to the [AWS Vulnerability Disclosure Program](https://hackerone.com/amazon_web_services) via HackerOne or send your report via email.

For more details, visit the [AWS Vulnerability Reporting Page](http://aws.amazon.com/security/vulnerability-reporting/).

Thank you in advance for collaborating with us to help protect our customers.

If a credential may have leaked, rotate it first and report second — see [Credentials](#credentials).

---

The rest of this page describes what the provider handles, where it puts it, and what it does not do,
so that you can review it before adopting it.

## What it is

A Terraform provider: a binary Terraform launches as a local subprocess and speaks to over gRPC on
a local socket (HashiCorp go-plugin). It makes outbound HTTPS calls to one agentic CX designer (ACXD) SDK endpoint. It is not a
service, listens on no port a user configures, and accepts no inbound network connection.

## Credentials

**One credential: an ACXD API token** (`acxd_live_…`), sent as the `x-api-key` header. There is no
SigV4 and no AWS credential involved.

| Property | Detail |
|---|---|
| Where it comes from | The `api_token` attribute or `ACXD_SDK_API_TOKEN`. The environment variable is the documented path |
| Lifetime | **It does not expire.** A leaked token stays valid until revoked |
| Scope | Resolves to exactly one team, which is one Amazon Connect instance, in one region |
| In logs | Never, and **tested** rather than asserted. `internal/client/credential_leak_test.go` drives a canary token through the success, 401 and retry log paths against a captured `tflog` sink, and checks the returned error, query string and request body too |
| In state | Never. `api_token` is a provider attribute, and Terraform does not persist provider configuration |

The token is marked `Sensitive` in the schema, so it is redacted in plan and apply output.

**The complete set of Sensitive attributes is pinned by a test.** `TestSensitiveAttributeInventory`
compares the exact set across resources, data sources, the provider block *and* nested attributes, so
adding a credential-bearing attribute fails the build until it is listed with a reason — and removing
a marking fails too. `TestSecretishNamesAreMarkedSensitive` is a second net for an attribute named
like a credential that was never marked at all. The table below is written from that inventory.

One thing `Sensitive` does **not** do: redact a value inside a diagnostic message the provider composed
itself. It governs where Terraform renders a value. A validator that echoes a rejected value is
therefore safe on an enum and unsafe on a secret — noted in the code at the one validator that does it.

## What lands in Terraform state

**State is not encrypted by Terraform.** `Sensitive` controls console redaction, not storage — so
anything below is cleartext in the state file, and the state file should live in an encrypted
backend with access control.

**Keep the secrets you supply out of state with write-only arguments.** On Terraform 1.11 or later,
set `acxd_secret.value_wo` instead of `value`, and each webhook header's `value_wo` instead of
`value`. Terraform never stores a write-only value in plan or state; the provider reads it from
configuration at apply time. To rotate one, change the value and bump the matching
`value_wo_version`, because Terraform cannot see a change to a write-only value. The non-write-only
`value` attributes remain for older Terraform versions.

**The service returns secret values on read, and the provider does not store them.** Since December
2026, reading a secret returns its value, and reading or listing data requests returns every webhook
header value, sensitive or not, to any caller allowed to read them, including the predefined
read-only role. The provider never copies either into state:

- `acxd_secret` and the `acxd_secret` data source drop the secret's value.
- Importing an `acxd_data_request`, and the `acxd_data_request` data source, drop every header value
  and a plaintext OAuth `client_secret`. Placeholder references such as `{name:NLX.Secret}` are kept,
  because they name a secret rather than hold one.
- A normal refresh never reads a webhook back into state.

That does not protect the values from anyone who can call the API. Treat read access to a workspace as
access to its secrets, and keep webhook header secrets in an `acxd_secret` referenced as
`{<name>:NLX.Secret}`. Then the data request holds only the reference.

| Attribute | Why it is there |
|---|---|
| `acxd_secret.value` | Only if you use `value` rather than `value_wo`. The provider never reads it back, so it is not imported |
| `acxd_data_request.webhook.headers[].value`, `webhook.environments{}.headers[].value` | Only if you use `value` rather than `value_wo`. Shared secrets for outbound webhooks live here |
| `acxd_data_request.webhook_json`, and the `acxd_data_request` data source's `webhook_json` | The free-form webhook config (used for MCP and `provider` webhooks the typed block does not model, and filled by importing a flow-module data request), and the data source's copy of it. Headers inside it hold shared secrets, and a blob cannot have write-only parts, so the whole attribute is Sensitive. Use the typed `webhook` block |
| `acxd_data_request.webhook.oauth.client_secret` | A **reference** to an OAuth client secret, `{<name>:NLX.Secret}`, not the secret: the secret itself lives in an `acxd_secret`, which can be write-only. The provider refuses a plaintext value here at plan time, because the service would store it as written and return it on every read. Marked Sensitive anyway, as the SDK model marks it |
| `acxd_context_variable.fields_json` | Deprecated free-form blob merged verbatim into the request; the provider cannot tell what is in it |
| `acxd_knowledge_base_document.upload_url` / `upload_fields_json` | A pre-signed S3 POST — a short-lived **write** credential for the knowledge base bucket. Returned by the service, so it cannot be write-only |
| `acxd_live_sync_script.api_key` | The key the browser SDK uses to reach a live sync script. Server-issued and **long-lived**, and embedded in a customer-facing page, so treat a leak as a rotation rather than a wait. Returned by the service, so it cannot be write-only |

All are marked `Sensitive`; the write-only `value_wo` attributes are Sensitive too, so they never
print in plan output. Two tests pin this: `TestSensitiveAttributeInventory` lists every Sensitive
attribute, and `TestWriteOnlyAttributeInventory` lists every write-only one and checks each has its
`value` twin and `value_wo_version`. An end-to-end test runs the real Terraform CLI against a local
fake of the API and fails if a write-only value is missing from the request or present in state.

## Transport

- **HTTPS only, enforced.** `endpoint` accepts `http://` only for a loopback host (`127.0.0.0/8`,
  `::1`, `localhost`), so a test can point at a local server; `http://` to any routable host is
  refused at validation, because it would put the non-expiring token on the wire in cleartext. The
  regional endpoint the provider derives is always `https://api.acxd.connect.<region>.amazonaws.com`,
  and it is derived only for partitions that use that suffix (commercial and GovCloud). For a China or
  isolated-partition region the provider refuses to derive one and asks for an explicit `endpoint`,
  rather than send the token to the wrong partition's namespace.
- **TLS 1.2 or later, enforced.** The client sets TLS 1.2 as its minimum explicitly, so a server (or
  anything in between) offering only TLS 1.0 or 1.1 is refused; a test confirms both are refused
  and that TLS 1.2+ works. Otherwise Go's defaults and the system trust store: **no
  `InsecureSkipVerify` anywhere**, no custom certificate handling, no pinning, no cipher-suite
  overrides.
- **Redirects are never followed.** Go's HTTP client would copy the `x-api-key` header to a
  redirect target, even on another host, so any 3xx response is an error that names the `Location`
  instead. The SDK gateway does not redirect; a redirect means `endpoint` points at something else.
- No proxy handling beyond Go's standard `HTTP_PROXY`/`HTTPS_PROXY` support.

## What it deliberately does not do

- **No shell execution.** No `os/exec`, no `exec.Command`, no shelling out anywhere.
- **No `unsafe`**, no cgo (`CGO_ENABLED=0`), no plugin loading, no reflection-based dispatch on
  user input.
- **No filesystem writes.** It reads no configuration file of its own and writes nothing to disk;
  Terraform owns state.
- **No credential discovery.** It never reads `~/.aws`, a keychain, an instance metadata endpoint,
  or any ambient credential. Only the token you supply.
- **No request can be retargeted by a resource id.** Item paths are built by concatenation, so the
  client refuses a path with a `..` segment (before *or* after percent-decoding), an empty segment, or
  a fragment. The empty-segment case is the one that matters: an id that arrived empty would turn a
  delete-one-item request into one against the collection. A `/` inside an id is still allowed,
  because a knowledge-base document id is an S3 object key.
- **No telemetry.** Nothing is reported anywhere except the ACXD endpoint you configure.

`math/rand` is used in exactly one place — retry backoff jitter — and is annotated `#nosec G404`
with the reasoning inline. It is not used for any token, key, nonce or identifier.

## Automated scanning

CI runs these on every push:

| Scanner | Covers |
|---|---|
| `govulncheck` | Known CVEs in dependencies **and the Go standard library**, call-graph aware — it reports only what the code can actually reach |
| `gosec` | Go-specific security lints (weak crypto, command injection, path traversal, unhandled errors) |
| `golangci-lint` | Includes `gosec`, plus `bodyclose` and `errorlint`, which catch a leaked connection and a broken error-classification chain |
| Secret scanning | A custom rule for the `acxd_live_…` token format, with a test that keeps the rule free of false positives |

Every scanner is **version-pinned**, so a new upstream rule cannot turn an unchanged commit red.
Suppressions are inline and carry a reason.

Automated scanning does not examine whether the resource model is correct, whether state handling
suits your compliance posture, or whether the service is appropriate for your data. Those remain
your review.

## Release integrity

The project publishes **source only**: a release is a version tag, and no prebuilt binaries are
distributed. `scripts/install.sh` fetches the tagged source through the Go module proxy and verifies
it against the public Go checksum database (`sum.golang.org`), a transparency log that every Go
client checks. A tag cannot be silently changed after it is first fetched by anyone, because the log
would then disagree with the content. The script turns off any local setting that would skip that
check (`GONOSUMDB`, `GOPRIVATE`, `GOINSECURE`, `GOFLAGS=-insecure`) for its own commands, verifies
every dependency against the release's `go.sum`, and builds with the exact Go toolchain the release
declares, so the result is reproducible and can be compared byte-for-byte with anyone else's build.

## Dependencies

Direct dependencies are HashiCorp's `terraform-plugin-framework`, `terraform-plugin-go`,
`terraform-plugin-log`, `terraform-plugin-testing` and `terraform-json`. Everything else is
transitive.

`go.mod` pins a **minimum Go toolchain that excludes known standard-library vulnerabilities** —
`govulncheck` covers the stdlib, and building with a stale Go patch release is enough to make an
otherwise-clean module unsafe. CI builds with `-mod=readonly`, so dependency drift fails the build
rather than resolving silently.

## If you are adopting this on a team

1. **Use a remote backend with encryption at rest and access control, from the first apply.** State
   holds the values listed above in cleartext, and a local state file tends to end up in a git repo,
   a chat message or a laptop backup. Migrating later means moving secrets, not just a file.
2. **One token per person. Never a shared one.** A token cannot be scoped narrower than the team, so
   a shared token is a shared blast radius with no attribution. Revoking one person means revoking
   everyone.
3. **Know that `workspace_id` is the only thing separating you from a colleague's workspace.**
   Authorization is at the **team** level: your token can write to every workspace on the Connect
   instance. A typo in `workspace_id` is a successful apply into somebody else's application, not an error.
   Pin the value in a tfvars file or a variable default rather than retyping it.
4. **Apply to production from a pipeline with an approval gate, not from a laptop.** The token does
   not expire, so a pipeline can hold it as a stored secret. Because a token reaches every workspace,
   this has to be enforced by controlling who holds a token and where apply runs — the provider cannot
   tell a scratch workspace from the one serving customers.
5. **Never put a token in a `.tf` or `.tfvars` file, even briefly.** Copy this repository's
   `.gitignore` entries into the configuration repository where you actually use the provider.

**An ACXD API token does not expire.** A leak cannot be waited out. Rotate, then investigate.

## Known gaps

- **Tokens can only be issued interactively.** A token is minted from a browser session, so
  provisioning and rotating one is always a manual step. The provider itself runs unattended.
- **Retry and backoff are unit-tested, never exercised against real throttling.**
- **Pagination past the first page has no acceptance test.** The code follows `nextToken` and errors
  on a repeated one rather than truncating silently, and it has been seen to page past the first page
  by hand, but no test in the acceptance suite depends on it.
