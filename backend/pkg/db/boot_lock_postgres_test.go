package db

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Two replicas started together must do their boot work one after the other.
func TestBootWorkRunsInOneReplicaAtATime(t *testing.T) {
	_, gdb := postgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var mu sync.Mutex
	inside, most := 0, 0
	var boots sync.WaitGroup
	for range 3 {
		boots.Add(1)
		go func() {
			defer boots.Done()
			release, err := LockBoot(ctx, gdb)
			if err != nil {
				t.Errorf("lock: %v", err)
				return
			}
			mu.Lock()
			inside++
			most = max(most, inside)
			mu.Unlock()
			if err := Migrate(gdb); err != nil {
				t.Errorf("migrate: %v", err)
			}
			mu.Lock()
			inside--
			mu.Unlock()
			release()
		}()
	}
	boots.Wait()
	if most != 1 {
		t.Fatalf("%d replicas did their boot work at once", most)
	}
}
