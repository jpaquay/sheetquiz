package qr

import (
	"sync"
	"testing"
)

func TestQRHardenR54CacheEvictionAndBytes(t *testing.T) {
	t.Run("zero_or_negative_limits", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(-1, -100)
		if cache.maxSize <= 0 || cache.maxBytes <= 0 {
			t.Errorf("expected positive normalized limits, got size=%d, bytes=%d", cache.maxSize, cache.maxBytes)
		}
	})

	t.Run("concurrent_cache_stress_race", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(5, 1024)
		var wg sync.WaitGroup
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					key := string(rune('a' + (j % 10)))
					cache.put(key, []byte("fake-png-data"))
					cache.get(key)
				}
			}(i)
		}
		wg.Wait()
	})
}
