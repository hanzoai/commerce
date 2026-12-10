package hashid

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

type testKey struct {
	kind      string
	intID     int64
	stringID  string
	namespace string
}

func (k testKey) Kind() string      { return k.kind }
func (k testKey) IntID() int64      { return k.intID }
func (k testKey) StringID() string  { return k.stringID }
func (k testKey) Namespace() string { return k.namespace }

func TestNamespaceCacheConcurrentAccess(t *testing.T) {
	ctx := context.Background()

	const workers = 16
	const iterations = 200

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				ns := fmt.Sprintf("org-%d-%d", worker, i%17)
				id := int64(worker*1000 + (i % 17) + 1)

				RegisterNamespace(ns, id)

				if got := encodeNamespace(ctx, ns); got != int(id) {
					t.Errorf("encodeNamespace(%q) = %d, want %d", ns, got, id)
					return
				}

				if gotName, err := decodeNamespace(ctx, int(id)); err != nil || gotName != ns {
					t.Errorf("decodeNamespace(%d) = (%q, %v), want (%q, nil)", id, gotName, err, ns)
					return
				}

				// Exercise uncached namespace lookup & cache write concurrently.
				uncached := fmt.Sprintf("uncached-%d-%d", worker, i)
				_ = encodeNamespace(ctx, uncached)

				encoded := EncodeKey(ctx, testKey{
					kind:      "order",
					intID:     int64(i + 1),
					namespace: ns,
				})
				if encoded == "" {
					t.Errorf("EncodeKey returned empty string for ns=%q", ns)
					return
				}
				decoded, err := DecodeKey(ctx, encoded)
				if err != nil {
					t.Errorf("DecodeKey(%q) error: %v", encoded, err)
					return
				}
				if decoded.Namespace() != ns {
					t.Errorf("DecodeKey(%q).Namespace() = %q, want %q", encoded, decoded.Namespace(), ns)
					return
				}
			}
		}(w)
	}
	wg.Wait()
}
