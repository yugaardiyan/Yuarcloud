package handler

import "sync"

// backgroundTracker owns work detached from an HTTP request so shutdown can
// stop accepting new tasks and wait for the ones already running before the
// database or storage is closed.
type backgroundTracker struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	closing bool
}

func (t *backgroundTracker) start(fn func()) bool {
	t.mu.Lock()
	if t.closing {
		t.mu.Unlock()
		return false
	}
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer t.wg.Done()
		fn()
	}()
	return true
}

func (t *backgroundTracker) wait() {
	t.mu.Lock()
	t.closing = true
	t.mu.Unlock()
	t.wg.Wait()
}

// WaitBackground rejects new detached work and waits for every task already
// launched by this handler to finish.
func (h *FileHandler) WaitBackground() {
	if h == nil {
		return
	}
	h.background.wait()
}
