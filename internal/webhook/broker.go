package webhook

import "sync"

// Broker fans out newly captured requests to active SSE listeners per endpoint.
type Broker struct {
	mu   sync.Mutex
	subs map[int]map[chan CapturedRequest]struct{}
}

func NewBroker() *Broker {
	return &Broker{
		subs: make(map[int]map[chan CapturedRequest]struct{}),
	}
}

// Subscribe registers a listener channel for endpointID and returns an unsubscribe cleanup function.
func (b *Broker) Subscribe(endpointID int) (chan CapturedRequest, func()) {
	ch := make(chan CapturedRequest, 16)

	b.mu.Lock()
	if b.subs[endpointID] == nil {
		b.subs[endpointID] = make(map[chan CapturedRequest]struct{})
	}
	b.subs[endpointID][ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if listeners, ok := b.subs[endpointID]; ok {
			delete(listeners, ch)
			if len(listeners) == 0 {
				delete(b.subs, endpointID)
			}
		}
		b.mu.Unlock()
	}
}

// Publish sends req to all active listeners for endpointID without blocking capture.
func (b *Broker) Publish(endpointID int, req CapturedRequest) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for ch := range b.subs[endpointID] {
		select {
		case ch <- req:
		default:
		}
	}
}

// Reset closes and removes all active subscriber channels.
func (b *Broker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()

	for epID, listeners := range b.subs {
		for ch := range listeners {
			close(ch)
		}
		delete(b.subs, epID)
	}
}