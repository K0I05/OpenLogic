// Package ui serves the browser interface that the three programs share.
package ui

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/K0I05/OpenLogic/internal/traffic"
)

// Hub gathers updates and sends them to every open window ten times a second.
// Only the newest value of each topic is kept, so a fast poll cannot flood
// the interface.
type Hub struct {
	mu      sync.Mutex
	latest  map[string]any
	traffic []traffic.Entry
	skipped int
	clients map[chan []byte]struct{}
	seen    bool
	idle    time.Time
}

const trafficBatch = 200

// NewHub starts the update loop.
func NewHub() *Hub {
	h := &Hub{latest: map[string]any{}, clients: map[chan []byte]struct{}{}, idle: time.Now()}
	go func() {
		for range time.Tick(100 * time.Millisecond) {
			h.flush()
		}
	}()
	return h
}

// Publish queues the newest value for a topic. v must not change afterwards.
func (h *Hub) Publish(topic string, v any) {
	h.mu.Lock()
	h.latest[topic] = v
	h.mu.Unlock()
}

// Traffic queues one history entry.
func (h *Hub) Traffic(e traffic.Entry) {
	h.mu.Lock()
	h.traffic = append(h.traffic, e)
	if len(h.traffic) > trafficBatch {
		h.skipped += len(h.traffic) - trafficBatch
		h.traffic = append([]traffic.Entry(nil), h.traffic[len(h.traffic)-trafficBatch:]...)
	}
	h.mu.Unlock()
}

func (h *Hub) flush() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.latest) == 0 && len(h.traffic) == 0 {
		return
	}
	if len(h.clients) > 0 {
		msg, err := json.Marshal(map[string]any{"topics": h.latest, "traffic": h.traffic, "skipped": h.skipped})
		if err == nil {
			for c := range h.clients {
				select {
				case c <- msg:
				default: // this window is not keeping up; it reloads on reconnect
					delete(h.clients, c)
					close(c)
				}
			}
		}
	}
	h.latest, h.traffic, h.skipped = map[string]any{}, nil, 0
}

func (h *Hub) join() chan []byte {
	c := make(chan []byte, 64)
	h.mu.Lock()
	h.clients[c], h.seen = struct{}{}, true
	h.mu.Unlock()
	return c
}

func (h *Hub) leave(c chan []byte) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c)
	}
	h.idle = time.Now()
	h.mu.Unlock()
}

// abandoned reports whether every window has been closed for at least d.
func (h *Hub) abandoned(d time.Duration) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen && len(h.clients) == 0 && time.Since(h.idle) > d
}
