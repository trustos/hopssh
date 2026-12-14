package api

import "testing"

// TestParseHeartbeatNext: HOPSSH_HEARTBEAT_NEXT, unset or empty is the default,
// and anything else must be a whole number of seconds in the agent's range.
func TestParseHeartbeatNext(t *testing.T) {
	cases := []struct {
		in   string
		want int
		bad  bool
	}{
		{"", 60, false},
		{"5", 5, false},
		{"30", 30, false},
		{"75", 75, false},
		{"76", 0, true},
		{"80", 0, true},
		{"4", 0, true},
		{"81", 0, true},
		{"soon", 0, true},
		{"1.5", 0, true},
		{"-5", 0, true},
		{" 5", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseHeartbeatNext(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("ParseHeartbeatNext(%q) = %d, want an error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseHeartbeatNext(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
}
