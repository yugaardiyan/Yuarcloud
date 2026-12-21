package handler

import (
	"testing"
	"time"
)

func TestBackgroundTrackerWaitsAndRejectsNewWork(t *testing.T) {
	var tracker backgroundTracker
	release := make(chan struct{})
	if !tracker.start(func() { <-release }) {
		t.Fatal("first task was rejected")
	}

	waited := make(chan struct{})
	go func() {
		tracker.wait()
		close(waited)
	}()

	select {
	case <-waited:
		t.Fatal("wait returned before the task finished")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait did not return after the task finished")
	}
	if tracker.start(func() {}) {
		t.Fatal("start accepted work after wait began")
	}
}
