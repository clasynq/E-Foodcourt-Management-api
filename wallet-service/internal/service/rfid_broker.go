package service

import (
	"sync"
	"wallet-service/internal/model"
)

// RfidTapBroker fans out live hardware RFID card tap events to connected SSE clients.
type RfidTapBroker struct {
	mu          sync.RWMutex
	subscribers map[chan model.LiveRfidTapEvent]struct{}
}

func NewRfidTapBroker() *RfidTapBroker {
	return &RfidTapBroker{
		subscribers: make(map[chan model.LiveRfidTapEvent]struct{}),
	}
}

func (b *RfidTapBroker) Subscribe() (<-chan model.LiveRfidTapEvent, func()) {
	ch := make(chan model.LiveRfidTapEvent, 16)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()

	unsubscribe := func() {
		b.mu.Lock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
	return ch, unsubscribe
}

func (b *RfidTapBroker) Publish(evt model.LiveRfidTapEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subscribers {
		select {
		case ch <- evt:
		default:
			// Drop oldest or skip slow client so hardware requests never block
		}
	}
}

