package a

import "sync"

type s struct {
	sync.Mutex
	rw sync.RWMutex
}

func f(x *s, mu *sync.Mutex, other *sync.Mutex) {
	x.Lock()
	x.Unlock() // want `empty critical section`
	x.rw.RLock()
	x.rw.RUnlock() // want `empty critical section`
	mu.Lock()
	println()
	mu.Unlock()
	mu.Lock()
	other.Unlock()
	mu.Lock()
	defer mu.Unlock()
	x.rw.RLock()
	x.rw.Unlock()
}
