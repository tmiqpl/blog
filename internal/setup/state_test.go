package setup

import "testing"

func TestStateTransitions(t *testing.T) {
	var absent *State
	absent.MarkDone()
	if !absent.Done() {
		t.Error("未注入状态不应触发初始化")
	}
	for _, initial := range []bool{false, true} {
		state := NewState(initial)
		if state.Done() != initial {
			t.Fatalf("wrong initial state: %v", initial)
		}
		state.MarkDone()
		state.MarkDone()
		if !state.Done() {
			t.Error("重复标记后不应重新进入初始化")
		}
	}
}
