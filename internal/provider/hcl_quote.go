// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// hclQuote renders s as a double-quoted HCL string a user can paste into configuration as it is,
// which a Go %q does not produce: HCL reads `${` and `%{` as template sequences, so they are
// escaped as `$${` and `%%{`, and control characters are written as \uXXXX.
func hclQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		next := s[i+size:]
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '$' && strings.HasPrefix(next, "{"):
			b.WriteString("$$")
		case r == '%' && strings.HasPrefix(next, "{"):
			b.WriteString("%%")
		case unicode.IsControl(r) || (r == utf8.RuneError && size == 1):
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}

// hclList renders a string list the way HCL writes one: ["a", "b"].
func hclList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = hclQuote(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
