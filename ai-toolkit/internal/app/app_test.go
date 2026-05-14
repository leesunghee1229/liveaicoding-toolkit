package app

import "testing"

func TestCalcBackoff(t *testing.T) {
	testCases := []struct {
		name     string
		failures int
		expected string
	}{
		{
			name:     "non-positive failures fall back to initial delay",
			failures: 0,
			expected: "20s",
		},
		{
			name:     "first failure waits 20 seconds",
			failures: 1,
			expected: "20s",
		},
		{
			name:     "second failure doubles to 40 seconds",
			failures: 2,
			expected: "40s",
		},
		{
			name:     "third failure doubles to 80 seconds",
			failures: 3,
			expected: "1m20s",
		},
		{
			name:     "fourth failure doubles to 160 seconds",
			failures: 4,
			expected: "2m40s",
		},
		{
			name:     "backoff is capped at five minutes",
			failures: 10,
			expected: "5m0s",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := calcBackoff(tc.failures).String(); got != tc.expected {
				t.Fatalf("calcBackoff(%d) = %s, want %s", tc.failures, got, tc.expected)
			}
		})
	}
}
