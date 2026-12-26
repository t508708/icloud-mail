package hmesync

import "testing"

func TestNotifyAutomaticLogins(t *testing.T) {
	s := &Service{}
	s.NotifyAutomaticLogins([]int64{-1, 0})
	if len(s.autoLoginWake) != 0 {
		t.Fatal("invalid IDs produced a wake")
	}
	s.NotifyAutomaticLogins([]int64{7, 7, 8, 0, -1})
	s.NotifyAutomaticLogin(9)
	s.NotifyAutomaticLogins([]int64{8, 10})
	if len(s.autoLoginWake) != 1 {
		t.Fatal("expected one coalesced wake")
	}
	<-s.autoLoginWake
	ids := s.takeAutomaticLoginEvents()
	if len(ids) != 4 {
		t.Fatal(ids)
	}
	for id := int64(7); id <= 10; id++ {
		if _, ok := ids[id]; !ok {
			t.Fatalf("lost id %d", id)
		}
	}
}
