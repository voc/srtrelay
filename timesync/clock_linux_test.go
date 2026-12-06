package timesync

import "testing"

// TestClockProblems reads this computer's state, which needs no privileges
func TestClockProblems(t *testing.T) {
	problems, attrs, err := clockProblems()
	if err != nil {
		t.Fatal(err)
	}
	t.Log(problems, attrs)
}
