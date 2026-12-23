// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/types"

// tagLabelObjects turns tag labels into the AnalyticsTagReference list the API takes.
func tagLabelObjects(labels []any) []any {
	out := make([]any, 0, len(labels))
	for _, l := range labels {
		out = append(out, map[string]any{"label": l})
	}
	return out
}

// tagLabelsFromAny reads an AnalyticsTagReference list back into labels, or nil when absent. A plain
// string entry is accepted too, in case a response carries one.
func tagLabelsFromAny(v any) []types.String {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]types.String, 0, len(raw))
	for _, e := range raw {
		switch t := e.(type) {
		case map[string]any:
			if l, ok := t["label"].(string); ok {
				out = append(out, types.StringValue(l))
			}
		case string:
			out = append(out, types.StringValue(t))
		}
	}
	return out
}
