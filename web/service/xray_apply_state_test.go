package service

import (
	"errors"
	"testing"
)

func TestConfigApplyStatusPendingWhileRestartInProgress(t *testing.T) {
	recordApplySuccess("hash-prev", 0)
	recordApplyFailure("hash-bad", false, errors.New("bind: address already in use"))

	applyInProgress.Store(true)
	defer applyInProgress.Store(false)

	s := &XrayService{}
	st := s.GetConfigApplyStatus()
	if st.State != ConfigApplyStatePending {
		t.Fatalf("expected state=%q while applyInProgress=true, got %q", ConfigApplyStatePending, st.State)
	}
	if !st.NeedRestart {
		t.Fatalf("expected NeedRestart=true while applyInProgress=true")
	}
}
