// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// terraform-provider-acxd — a Terraform provider for the Amazon Connect ACXD Platform SDK.
//
// 21 resources and 21 data sources covering the control-plane surface: workspaces, applications and
// their builds and deployments, flows, slot types, data requests, knowledge bases and their articles,
// documents and publications, guardrails, modalities, context variables, secrets, analytics tags,
// roles, programmatic users, and live sync scripts and their builds and deployments.
//
// AUTH IS A STATIC BEARER TOKEN, which is the one thing a reader should know before adopting this.
// `api_token` is sent as `x-api-key`; it cannot be scoped by an IAM policy or an SCP, does not appear
// in CloudTrail as a principal, and does not work with instance profiles, IRSA or OIDC federation.
// SigV4 is the outstanding ask — see the Authentication section of the provider documentation.
// `terraform plan` and `go build` work without a token; `apply` does not.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/amazon-connect/terraform-provider-acxd/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
)

// version is overwritten at install time via `-ldflags "-X main.version=…"` (see
// scripts/install.sh). Without this var the ldflag is silently ignored by the linker
// and every installed binary reports itself as "dev".
// Regenerating the Registry documentation is `go generate ./...`, which is the convention a
// contributor and a CI job will both reach for first. `make docs` runs the same command; this exists so
// neither has to know that. Pinned rather than @latest so a generator release cannot silently reformat
// every page in an unrelated change.
//
//go:generate go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@v0.25.0 generate --provider-name acxd

var version = "dev"

// Generate the registry-shaped documentation. `go generate ./...` is the convention a Terraform
// provider developer expects to work, so it is wired here as well as behind `make docs` — the Makefile
// target pins the tfplugindocs version, and this directive routes to it rather than duplicating it.
//
//go:generate make -C . docs

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/amazon-connect/acxd",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err.Error())
	}
}
