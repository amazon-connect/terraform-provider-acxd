// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// WHY EVERY ACCEPTANCE TEST USES resource.Test AND NOT resource.ParallelTest.
//
// The framework's guidance is to prefer ParallelTest and reach for Test only when tests share state or
// cannot run concurrently. Both exceptions apply here, and they are properties of the service rather
// than of the tests:
//
//   - ONE WORKSPACE, FIXED NAMES. Every fixture is `zzprobe`-prefixed and most are named
//     deterministically (`zzprobeAccDriftFlow`, `zzprobe acc livesync`) so the sweeper can recognise
//     them. Two tests running concurrently would collide on the same id, and the second would fail on a
//     409 that says nothing about the code under test.
//   - THE SERVICE HAS A CREATE-RATE LIMIT. Concurrent creates of flows or slot types trip
//     "exceeded the limit of conversationTrees / intents items" — a 500. The provider serializes its own
//     creates behind a mutex for exactly this reason (create_rate_limit.go), but that mutex is
//     in-process and two parallel test binaries would defeat it.
//   - SHARED PARENTS. Several tests build an application, a build and a deployment; deployments are
//     limited per application, so parallel runs contend for a quota rather than for CPU.
//
// So this is a deliberate deviation, recorded here rather than left to look like an oversight. Should
// the suite ever get its own per-test workspace, ParallelTest becomes both correct and much faster.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Assertion helpers for the acceptance tests.
//
// Each takes the raw attribute string Terraform gives a TestCheckResourceAttrWith callback
// and returns a descriptive error, so a failure says WHAT was expected and why rather than
// just "value mismatch".

func mustContain(got, want, why string) error {
	if !strings.Contains(got, want) {
		return fmt.Errorf("expected value to contain %q (%s); got %.200s", want, why, got)
	}
	return nil
}

func mustBeAtLeast(got string, want int, why string) error {
	n, err := strconv.Atoi(got)
	if err != nil {
		return fmt.Errorf("expected a count, got %q: %w", got, err)
	}
	if n < want {
		return fmt.Errorf("expected at least %d (%s); got %d", want, why, n)
	}
	return nil
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func mustLookLikeUUID(got, why string) error {
	if !uuidRe.MatchString(got) {
		return fmt.Errorf("expected a UUID (%s); got %q", why, got)
	}
	return nil
}
