package app

import "sync"

// Bus is the in-process event channel between the domain layer and whatever UI
// hosts it. It replaces Wails' runtime.EventsEmit with the same fire-and-forget
// semantics: emitters never block on missing subscribers, and payloads keep
// their Go types (no JSON hop). Handlers run synchronously on the emitter's
// goroutine — UI subscribers must hand work to their own thread (fyne.Do).
type Bus struct {
	mu   sync.RWMutex
	subs map[string]map[int]func(args []any)
	next int
}

func NewBus() *Bus {
	return &Bus{subs: map[string]map[int]func(args []any){}}
}

// Subscribe registers a handler for an event name and returns an unsubscribe
// function. Safe to call from any goroutine.
func (b *Bus) Subscribe(event string, fn func(args []any)) (unsub func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[event] == nil {
		b.subs[event] = map[int]func(args []any){}
	}
	id := b.next
	b.next++
	b.subs[event][id] = fn
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subs[event], id)
	}
}

// Emit fans an event out to all current subscribers, synchronously.
func (b *Bus) Emit(event string, args ...any) {
	b.mu.RLock()
	handlers := make([]func(args []any), 0, len(b.subs[event]))
	for _, fn := range b.subs[event] {
		handlers = append(handlers, fn)
	}
	b.mu.RUnlock()
	for _, fn := range handlers {
		fn(args)
	}
}
