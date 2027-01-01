package game

import (
	"sync"
	"testing"
)

func TestClientConnHardenR55EdgesAndRace(t *testing.T) {
	t.Run("nil_client_conn_methods", func(t *testing.T) {
		var nilConn *ClientConn
		if df := nilConn.DroppedFrames(); df != 0 {
			t.Errorf("nilConn.DroppedFrames() = %d, want 0", df)
		}
		if ok := nilConn.Enqueue([]byte("test")); ok {
			t.Error("nilConn.Enqueue() = true, want false")
		}
		// Should not panic
		nilConn.closeSend()
	})

	t.Run("closed_and_buffer_full_enqueue", func(t *testing.T) {
		sendCh := make(chan []byte, 1)
		c := &ClientConn{
			ID:     "player-r55",
			SendCh: sendCh,
		}
		// Fill buffer
		sendCh <- []byte("first")

		// Enqueue should fail because buffer is full (default case)
		if ok := c.Enqueue([]byte("second")); ok {
			t.Error("Enqueue on full buffer should return false")
		}
		if df := c.DroppedFrames(); df != 1 {
			t.Errorf("DroppedFrames() = %d, want 1", df)
		}

		// Close send
		c.closeSend()
		if ok := c.Enqueue([]byte("third")); ok {
			t.Error("Enqueue on closed conn should return false")
		}
		// Double close should be safe via sync.Once
		c.closeSend()
	})

	t.Run("concurrent_enqueue_and_dropped_frames_race", func(t *testing.T) {
		sendCh := make(chan []byte, 16)
		c := &ClientConn{
			ID:     "player-r55-concurrent",
			SendCh: sendCh,
		}
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				for j := 0; j < 100; j++ {
					c.Enqueue([]byte("data"))
					_ = c.DroppedFrames()
				}
			}(i)
		}
		wg.Wait()
		c.closeSend()
	})
}
