# Full-parity example — the complete example-insurance application as IaC

**41 resources:** 10 flows, 6 slot types, 7 data-requests, 3 context variables, 1 knowledge base
plus 10 articles, 1 application, 1 build, 2 deployments. Every name carries a prefix so this can be
applied alongside an existing application without colliding with it.

This is the reference example rather than the starting point — see
[`examples/main.tf`](../main.tf) for a readable 8-resource version of the same application.

## Applying it

```sh
export ACXD_REGION=<your-connect-region>
export ACXD_SDK_API_TOKEN=<an acxd_live_... API token>
export ACXD_WORKSPACE_ID=<a workspace you can reach>
export TF_VAR_webhook_shared_secret=<the secret your webhook expects>

terraform init && terraform apply
```

No `-parallelism` flag is needed: the provider serializes the creates that trip the service's
create-rate limit.

`webhook_shared_secret` has no default on purpose — it is a real credential, and a default would
invite committing one.
