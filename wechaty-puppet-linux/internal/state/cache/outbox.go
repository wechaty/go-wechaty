// Package cache provides bounded, concurrency-safe in-memory runtime caches
// used by package puppet (outbox media/recall caches, downloaded media cache
// with singleflight deduplication and private raw XML isolation, mutation
// overlay, and observed contact/room registry).
package cache

import (
	"sync"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

const (
	DefaultOutboxMediaBytes = 64 << 20
	DefaultOutboxRecalls    = 10000
)

// OutboxMediaEntry holds sent source bytes for read-back via MessageFile.
type OutboxMediaEntry struct {
	Data []byte
	Name string
}

// OutboxMedia is a bounded FIFO store for recently sent media bytes.
type OutboxMedia struct {
	mu      sync.Mutex
	entries map[string]OutboxMediaEntry
	order   []string
	limit   int64
	bytes   int64
}

func NewOutboxMedia(limit int64) *OutboxMedia {
	if limit <= 0 {
		limit = DefaultOutboxMediaBytes
	}
	return &OutboxMedia{entries: make(map[string]OutboxMediaEntry), limit: limit}
}

func (s *OutboxMedia) Put(id string, entry OutboxMediaEntry) {
	if s == nil || id == "" || len(entry.Data) == 0 {
		return
	}
	size := int64(len(entry.Data))
	if size > s.limit {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.entries[id]; exists {
		return
	}
	for s.bytes+size > s.limit && len(s.order) > 0 {
		oldest := s.order[0]
		s.order = s.order[1:]
		old := s.entries[oldest]
		s.bytes -= int64(len(old.Data))
		delete(s.entries, oldest)
	}
	entry.Data = append([]byte(nil), entry.Data...)
	s.entries[id] = entry
	s.order = append(s.order, id)
	s.bytes += size
}

func (s *OutboxMedia) Get(id string) (OutboxMediaEntry, bool) {
	if s == nil {
		return OutboxMediaEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	return entry, ok
}

func (s *OutboxMedia) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = make(map[string]OutboxMediaEntry)
	s.order = nil
	s.bytes = 0
}

// OutboxRecall retains native recall coordinates for messages sent during the
// active session so MessageRecall works without a static desktop profile.
type OutboxRecall struct {
	mu      sync.Mutex
	targets map[string]driver.RecallRequest
	order   []string
	limit   int
}

func NewOutboxRecall(limit int) *OutboxRecall {
	if limit <= 0 {
		limit = DefaultOutboxRecalls
	}
	return &OutboxRecall{
		targets: make(map[string]driver.RecallRequest),
		limit:   limit,
	}
}

func (s *OutboxRecall) Put(messageID string, req driver.RecallRequest) {
	if s == nil || messageID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.targets[messageID]; exists {
		s.targets[messageID] = req
		return
	}
	s.targets[messageID] = req
	s.order = append(s.order, messageID)
	for len(s.order) > s.limit {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.targets, oldest)
	}
}

func (s *OutboxRecall) Get(messageID string) (driver.RecallRequest, bool) {
	if s == nil || messageID == "" {
		return driver.RecallRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.targets[messageID]
	return req, ok
}

func (s *OutboxRecall) Remove(messageID string) {
	if s == nil || messageID == "" {
		return
	}
	s.mu.Lock()
	delete(s.targets, messageID)
	s.mu.Unlock()
}

func (s *OutboxRecall) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.targets = make(map[string]driver.RecallRequest)
	s.order = nil
	s.mu.Unlock()
}
