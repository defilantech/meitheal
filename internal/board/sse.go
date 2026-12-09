/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package board

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	defaultCoalesceWindow = 150 * time.Millisecond
	sseKeepaliveInterval  = 20 * time.Second
)

// EventBroker fans out coalesced board update signals to connected SSE clients.
type EventBroker struct {
	mu          sync.Mutex
	subscribers map[chan struct{}]struct{}
	coalesce    time.Duration
	timerActive bool
}

// NewEventBroker constructs a broker that coalesces bursts within coalesceWindow.
func NewEventBroker(coalesceWindow time.Duration) *EventBroker {
	if coalesceWindow <= 0 {
		coalesceWindow = defaultCoalesceWindow
	}
	return &EventBroker{
		subscribers: make(map[chan struct{}]struct{}),
		coalesce:    coalesceWindow,
	}
}

// Subscribe returns a buffered notification channel and an unsubscribe callback.
func (b *EventBroker) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subscribers, ch)
		b.mu.Unlock()
	}
}

// Notify schedules a coalesced broadcast to all active subscribers.
func (b *EventBroker) Notify() {
	b.mu.Lock()
	if b.timerActive {
		b.mu.Unlock()
		return
	}
	b.timerActive = true
	b.mu.Unlock()

	time.AfterFunc(b.coalesce, b.flush)
}

func (b *EventBroker) flush() {
	b.mu.Lock()
	b.timerActive = false
	for ch := range b.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	b.mu.Unlock()
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	boardFilter := r.URL.Query().Get("board")
	sendSnapshot := func(ctx context.Context) error {
		snap, err := s.Store.Snapshot(ctx, boardFilter, s.Auth.ReadOnly)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: board\ndata: %s\n\n", raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	if err := sendSnapshot(r.Context()); err != nil {
		return
	}

	ch, unsub := s.Broker.Subscribe()
	defer unsub()

	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if err := sendSnapshot(r.Context()); err != nil {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
