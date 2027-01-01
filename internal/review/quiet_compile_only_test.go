package review

import "testing"

func TestQuietLineCompileOnly(t *testing.T) {
	for _, line := range []string{
		"AC1 green@head (red: missing)",
		"AC1 green@head (red: compile-only)",
	} {
		if !quietLine(line) {
			t.Errorf("AC2 %q must be a quiet line", line)
		}
	}
	if quietLine("AC1 green@head (red: other)") {
		t.Error("AC2 an unknown red reason must not be quiet")
	}
}
