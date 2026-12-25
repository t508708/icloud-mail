package events

import (
	"sync"
	"testing"
	"time"
)

func TestBusConcurrentPublishSubscribeAndCancel(t *testing.T) {
	bus := New()
	sub, err := bus.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	const perWorker = 40
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(account int64) {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				bus.Publish("mail_sync", "info", account, time.Now())
			}
		}(int64(i + 1))
	}
	wg.Wait()
	select {
	case <-sub.Wake():
	default:
		t.Fatal("subscriber did not receive a wakeup")
	}
	snapshot := bus.Snapshot(0, Capacity, time.Now(), func(int64) bool { return true })
	if len(snapshot.Items) != workers*perWorker {
		t.Fatalf("items=%d want=%d", len(snapshot.Items), workers*perWorker)
	}
	sub.Close()
	bus.Publish("mail_sync", "info", 1, time.Now())
	select {
	case <-sub.Wake():
		t.Fatal("closed subscriber received a wakeup")
	default:
	}
}
