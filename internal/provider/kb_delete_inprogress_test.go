// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"errors"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
)

// kbOperationInProgress decides whether `terraform destroy` waits or fails, so a status it does not
// recognize leaves a dangling knowledge base and a stuck state entry.
//
// It was written against the 400 observed and keyed on `res.Status != 400`. The service
// also uses 409 for the same transient state, which surfaced in a live acceptance run:
//
//	Error running post-test destroy, there may be dangling resources
//	Error: Delete knowledge_base failed
//	DELETE /sdk/knowledge-bases/145369d1-… → 409:
//	{"__type":"ConflictException","message":"Knowledge base creation or deletion is still in-progress."}
//
// A manual retry twenty seconds later returned 204, so it was the same wait under a different status.
func TestKbOperationInProgress(t *testing.T) {
	inProgress := errors.New(`DELETE /sdk/knowledge-bases/x → 409: {"__type":"ConflictException",` +
		`"message":"Knowledge base creation or deletion is still in-progress."}`)
	realValidation := errors.New(`DELETE /sdk/knowledge-bases/x → 400: {"__type":"ValidationException",` +
		`"message":"knowledgeBaseId must be a UUID"}`)

	tests := []struct {
		name string
		res  *client.Response
		err  error
		want bool
	}{
		{"409 ConflictException in-progress — the case that leaked a KB", &client.Response{Status: 409}, inProgress, true},
		{"400 ValidationException in-progress — the originally observed shape", &client.Response{Status: 400}, inProgress, true},
		{"400 that is a REAL validation error must fail fast", &client.Response{Status: 400}, realValidation, false},
		{"409 for some unrelated conflict must fail fast", &client.Response{Status: 409}, errors.New(`409: {"message":"name already exists"}`), false},
		{"500 is not this condition", &client.Response{Status: 500}, inProgress, false},
		{"404 is handled by the caller, not here", &client.Response{Status: 404}, inProgress, false},
		{"no response is not retryable", nil, inProgress, false},
		{"no error is not a failure at all", &client.Response{Status: 409}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := kbOperationInProgress(tt.res, tt.err); got != tt.want {
				t.Errorf("kbOperationInProgress = %v, want %v — a false here fails the destroy and "+
					"leaves a dangling knowledge base; a false positive burns the whole 3m deadline "+
					"on an error that will never clear", got, tt.want)
			}
		})
	}
}
