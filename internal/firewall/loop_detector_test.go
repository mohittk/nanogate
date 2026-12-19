package firewall

import (
	"testing"
	"time"
)

func TestLoopDetectorTripsRepeatedPrompt(t *testing.T) {
	detector := NewLoopDetector(60*time.Second, 3, 120*time.Second, 10, 0.92)
	session := "task-loop"
	prompt := "run the failing database migration and show the error"

	for i := 0; i < 2; i++ {
		tripped, _ := detector.Check(session, prompt)
		if tripped {
			t.Fatalf("tripped on message %d", i+1)
		}
	}
	tripped, similarity := detector.Check(session, prompt)
	if !tripped {
		t.Fatal("did not trip on third identical prompt")
	}
	if similarity < 0.92 {
		t.Fatalf("similarity = %f", similarity)
	}

	tripped, _ = detector.Check(session, "a completely different request")
	if !tripped {
		t.Fatal("tripped circuit did not remain active")
	}
}

func TestLoopDetectorAllowsDifferentPrompts(t *testing.T) {
	detector := NewLoopDetector(60*time.Second, 3, 120*time.Second, 10, 0.92)
	for i, prompt := range []string{"sunny weather", "database migration", "book a flight"} {
		tripped, _ := detector.Check("task-different", prompt)
		if tripped {
			t.Fatalf("unexpected trip on message %d", i+1)
		}
	}
}
