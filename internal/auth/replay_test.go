package auth

import (
	"testing"
	"time"
)

func TestReplayCache(t *testing.T) {
	c := NewReplayCache(time.Minute)
	if !c.Allow("k1") {
		t.Error("首次应放行")
	}
	if c.Allow("k1") {
		t.Error("重复应拒绝")
	}
	if !c.Allow("k2") {
		t.Error("不同键应放行")
	}
}

func TestReplayKey(t *testing.T) {
	c := &Claims{RunID: "42", RunAttempt: "1", SHA: "abc"}
	if got := c.ReplayKey(); got != "42/1/abc" {
		t.Errorf("ReplayKey = %q", got)
	}
}
