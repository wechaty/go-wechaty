package puppetlinux

import (
	"bytes"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/cache"
)

const maxOutboxMediaBytes = cache.DefaultOutboxMediaBytes

type outboxMedia struct {
	data []byte
	name string
}

type outboxMediaStore struct {
	inner *cache.OutboxMedia
}

func newOutboxMediaStore(limit int64) *outboxMediaStore {
	return &outboxMediaStore{inner: cache.NewOutboxMedia(limit)}
}

func (s *outboxMediaStore) put(id string, m outboxMedia) {
	if s == nil {
		return
	}
	s.inner.Put(id, cache.OutboxMediaEntry{Data: m.data, Name: m.name})
}

func (s *outboxMediaStore) get(id string) (outboxMedia, bool) {
	if s == nil {
		return outboxMedia{}, false
	}
	entry, ok := s.inner.Get(id)
	if !ok {
		return outboxMedia{}, false
	}
	return outboxMedia{data: entry.Data, name: entry.Name}, true
}

func (s *outboxMediaStore) clear() {
	if s != nil {
		s.inner.Clear()
	}
}

func (p *PuppetLinux) storeOutboxMedia(id, name string, data []byte) {
	if p.outboxMedia == nil {
		return
	}
	p.outboxMedia.put(id, outboxMedia{data: data, name: name})
}

func (p *PuppetLinux) outboxFileBox(id string) (*filebox.FileBox, bool) {
	media, ok := p.outboxMedia.get(id)
	if !ok {
		return nil, false
	}
	return filebox.FromStream(bytes.NewReader(media.data),
		filebox.WithName(media.name), filebox.WithSize(int64(len(media.data)))), true
}
