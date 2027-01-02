package bookkeeping

import "testing"

const sha = "0123456789abcdef0123456789abcdef01234567"

func TestClassifyBlockerDecision(t *testing.T) {
	pr := func(role, verdict, reason string) Basis {
		return Basis{Role: role, Verdict: verdict, Reason: reason, Head: sha, Dispatch: "d1", PR: 9}
	}
	pre := func(role, verdict, reason string) Basis {
		return Basis{Role: role, Verdict: verdict, Reason: reason, Dispatch: "d1"}
	}
	for _, tc := range []struct {
		name string
		in   Basis
		want DecisionKind
	}{
		// AC1 one kind per driver read
		{"AC1 planner block decomposes", pre("planner", "BLOCKED", ""), KindDecompose},
		{"AC1 validator security threat holds", pre("validator", "SECURITY_THREAT", ""), KindHold},
		{"AC1 validator already fixed escalates", pre("validator", "ALREADY_FIXED", ""), KindEscalate},
		{"AC1 validator duplicate escalates", pre("validator", "DUPLICATE", ""), KindEscalate},
		{"AC1 reviewer changes fixes", pr("reviewer", "CHANGES", ""), KindFix},
		{"AC1 security findings fix", pr("security", "FINDINGS", ""), KindFix},
		{"AC1 adversarial findings fix", pr("adversarial", "FINDINGS", ""), KindFix},
		{"AC1 qa fail fixes", pr("qa", "FAIL", ""), KindFix},
		{"AC1 unread blocked verdict escalates", pr("reviewer", "BLOCKED", ""), KindEscalate},
		{"AC1 spec-unusable escalates", pr("qa", "BLOCKED", "spec-unusable"), KindEscalate},
		{"AC1 confirmed is no decision", pre("validator", "CONFIRMED", ""), ""},
		{"AC1 passing verdict is no decision", pr("qa", "PASS", ""), ""},
		{"AC1 owner-stop holds", pr("qa", "BLOCKED", "owner-stop"), KindHold},
		{"AC1 manual-only holds", pr("qa", "BLOCKED", "manual-only"), KindHold},
		{"AC1 approval-required holds", pr("qa", "BLOCKED", "approval-required"), KindHold},
		{"AC1 security reason holds", pr("qa", "BLOCKED", "security"), KindHold},
		{"AC1 permission holds", pr("qa", "BLOCKED", "permission"), KindHold},
		{"AC1 a failing stage with no head escalates", Basis{Role: "reviewer", Verdict: "CHANGES", PR: 9}, KindEscalate},
		// AC2 transient reasons beat role defaults
		{"AC2 environment retries for qa", pr("qa", "BLOCKED", "environment"), KindRetry},
		{"AC2 rate-limited retries for a validator", pre("validator", "BLOCKED", "rate-limited"), KindRetry},
		{"AC2 verify-timeout retries", pr("qa", "BLOCKED", "verify-timeout"), KindRetry},
		{"AC2 provider quota retries for a planner", pre("planner", "BLOCKED", "provider-quota"), KindRetry},
		{"AC2 provider slot retries", pr("developer", "BLOCKED", "provider-slot"), KindRetry},
		{"AC2 a protected reason still holds", pr("qa", "BLOCKED", "security"), KindHold},
		// AC3 no verdict
		{"AC3 no verdict escalates", Basis{Role: "qa", PR: 9, Head: sha}, KindEscalate},
		// AC5 a pre-PR stage needs its dispatch
		{"AC5 a planner without a dispatch escalates", Basis{Role: "planner", Verdict: "BLOCKED"}, KindEscalate},
		{"AC5 a PR-stage block with no head escalates", Basis{Role: "developer", Verdict: "BLOCKED", PR: 9}, KindEscalate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := Classify(tc.in); got != tc.want {
				t.Fatalf("Classify(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	for _, v := range []string{"ALREADY_FIXED", "DUPLICATE", "BLOCKED", "CHANGES", "SECURITY_THREAT", "CONFIRMED"} {
		if got, _ := Classify(Basis{Role: "validator", Verdict: v, Dispatch: "d1"}); got == KindResolved {
			t.Errorf("AC1 verdict %s alone yielded resolved", v)
		}
	}
}

func TestBlockReadsOnlyTheOpeningLine(t *testing.T) {
	for _, tc := range []struct {
		name, role, verdict, msg, want string
	}{
		{"AC3 opening environment line", "qa", "BLOCKED", "BLOCKED: environment: docker down\nmore", "environment"},
		{"AC3 environment below the opening line", "qa", "BLOCKED", "BLOCKED: the build\nBLOCKED: environment: docker down", ""},
		{"AC3 verdict word in prose", "validator", "BLOCKED", "BLOCKED: unsure\nALREADY_FIXED and owner-stop", ""},
		{"AC3 rate limit", "validator", "BLOCKED", "BLOCKED: environment: rate-limited until 5", "rate-limited"},
		{"AC3 verify timeout", "qa", "BLOCKED", "BLOCKED: verify: timed out after 600000 ms", "verify-timeout"},
		{"AC3 protected reason", "qa", "BLOCKED", "BLOCKED: permission: denied", "permission"},
		{"AC3 a passing verdict reads nothing", "qa", "PASS", "BLOCKED: environment: x", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := blockReason(tc.role, tc.verdict, []byte(tc.msg)); got != tc.want {
				t.Fatalf("blockReason = %q, want %q", got, tc.want)
			}
		})
	}
}
