package qr

import (
	"sync"
	"testing"
)

func TestQRR217SafetyAndCacheEdges(t *testing.T) {
	if hasUnsafeRuneExceptInvalidUTF8("safe text r217") {
		t.Error("expected false for safe text")
	}

	etag := computeETag("https://example.com/?room=ROOM217")
	if etag == "" {
		t.Error("expected non-empty ETag")
	}

	if !ifNoneMatchMatches(etag, etag) {
		t.Error("expected If-None-Match to match ETag")
	}

	cache := newPNGLRUCacheWithByteLimit(10, 1024)
	cache.put("key1", []byte("pngdata1"))
	val, ok := cache.get("key1")
	if !ok || string(val) != "pngdata1" {
		t.Errorf("cache.get = %q, %v", val, ok)
	}
}

func TestQRR217CacheConcurrency(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(50, 4096)
	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := "key-r217"
			cache.put(key, []byte("data"))
			_, _ = cache.get(key)
		}(i)
	}
	wg.Wait()
}
