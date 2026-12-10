package shortid_test

import (
	"sync"
	"testing"

	"github.com/skskuzan/rd-linkforge/pkg/shortid"
)

// sameBytes returns the same byte forever, so only the counter can tell codes apart.
type sameBytes struct{}

func (sameBytes) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0x5a
	}
	return len(p), nil
}

func TestCodeGeneratorIsSafeForConcurrentUse(t *testing.T) {
	const (
		goroutines = 20
		perG       = 200
	)

	generator := shortid.NewCodeGenerator(sameBytes{})

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		codes = make(map[string]bool, goroutines*perG)
	)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perG {
				code, err := generator.Next()
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				codes[code] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(codes) != goroutines*perG {
		t.Errorf("distinct codes = %d, want %d: two goroutines got the same counter value", len(codes), goroutines*perG)
	}
}
