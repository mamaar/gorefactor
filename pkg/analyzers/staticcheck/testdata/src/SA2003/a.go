package a

import "sync"

func f(mu *sync.Mutex, rw *sync.RWMutex, other *sync.Mutex) {
	mu.Lock()
	defer mu.Lock() // want `deferring Lock right after having locked already; did you mean to defer Unlock\?`
	rw.RLock()
	defer rw.RLock() // want `did you mean to defer RUnlock\?`
	mu.Lock()
	defer other.Lock()
	mu.Lock()
	defer mu.Unlock()
}
