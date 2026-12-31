package history

import (
	"sync"
	"time"
)

// Patience is how long an answer waits for one project's checkout.
const Patience = 4 * time.Second

// Late reads places that may never answer, such as a folder on a disk that is
// gone or one that the system holds back until somebody allows it. An open file
// call cannot be called off, so the reader goes on without it, starts no second
// one for the same place, and takes what it brings when it comes after all.
type Late[T any] struct {
	mu sync.Mutex
	on map[string]*late[T]
}

type late[T any] struct {
	began time.Time
	done  chan struct{}
	value T
}

// Start begins a read unless the same one is still going or not yet taken.
func (l *Late[T]) Start(key string, read func() T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.on[key] != nil {
		return
	}
	one := &late[T]{began: time.Now(), done: make(chan struct{})}
	if l.on == nil {
		l.on = make(map[string]*late[T])
	}
	l.on[key] = one
	go func() {
		one.value = read()
		close(one.done)
	}()
}

// Take is what a started read brought. It waits at most limit after the start:
// a read that is stuck costs the first answer that time, and later ones none.
func (l *Late[T]) Take(key string, limit time.Duration) (value T, ok bool) {
	l.mu.Lock()
	one := l.on[key]
	l.mu.Unlock()
	if one == nil {
		return value, false
	}
	select {
	case <-one.done:
	default:
		timer := time.NewTimer(time.Until(one.began.Add(limit)))
		defer timer.Stop()
		select {
		case <-one.done:
		case <-timer.C:
			return value, false
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.on[key] == one {
		delete(l.on, key)
	}
	return one.value, true
}
