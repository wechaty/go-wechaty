package cache

import (
	"sync"

	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const (
	MaxDownloadedMediaItems = 128
	MaxDownloadedMediaBytes = 64 << 20
	MaxMediaXMLDescriptors  = 10000
)

type inflightCall struct {
	done chan struct{}
	err  error
}

// DownloadedMedia caches decrypted CDN media bytes with singleflight download
// deduplication and keeps raw inbound media XML descriptors (which contain CDN
// AES keys) isolated from MessagePayload.Text.
type DownloadedMedia struct {
	mu       sync.Mutex
	items    map[string]model.CachedBytes
	order    []string
	bytes    int64
	xmls     map[string]string
	xmlOrder []string

	sfMu     sync.Mutex
	inFlight map[string]*inflightCall
}

func NewDownloadedMedia() *DownloadedMedia {
	return &DownloadedMedia{
		items:    make(map[string]model.CachedBytes),
		xmls:     make(map[string]string),
		inFlight: make(map[string]*inflightCall),
	}
}

func (c *DownloadedMedia) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.items = make(map[string]model.CachedBytes)
	c.order = nil
	c.bytes = 0
	c.xmls = make(map[string]string)
	c.xmlOrder = nil
	c.mu.Unlock()
}

func (c *DownloadedMedia) PutXML(msgID, rawXML string) {
	if c == nil || msgID == "" || rawXML == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.xmls[msgID]; !exists {
		c.xmlOrder = append(c.xmlOrder, msgID)
		for len(c.xmlOrder) > MaxMediaXMLDescriptors {
			oldest := c.xmlOrder[0]
			c.xmlOrder = c.xmlOrder[1:]
			delete(c.xmls, oldest)
		}
	}
	c.xmls[msgID] = rawXML
}

func (c *DownloadedMedia) GetXML(msgID string) (string, bool) {
	if c == nil || msgID == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.xmls[msgID]
	return v, ok
}

func (c *DownloadedMedia) Get(key string) (model.CachedBytes, bool) {
	if c == nil || key == "" {
		return model.CachedBytes{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.items[key]
	if !ok {
		return model.CachedBytes{}, false
	}
	entry.Bytes = append([]byte(nil), entry.Bytes...)
	return entry, true
}

func (c *DownloadedMedia) Put(key string, entry model.CachedBytes) {
	if c == nil || key == "" || len(entry.Bytes) == 0 || int64(len(entry.Bytes)) > MaxDownloadedMediaBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, exists := c.items[key]; exists {
		c.bytes -= int64(len(old.Bytes))
	} else {
		c.order = append(c.order, key)
	}
	size := int64(len(entry.Bytes))
	for (len(c.order) > MaxDownloadedMediaItems || c.bytes+size > MaxDownloadedMediaBytes) && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		if old, ok := c.items[oldest]; ok {
			c.bytes -= int64(len(old.Bytes))
			delete(c.items, oldest)
		}
	}
	entry.Bytes = append([]byte(nil), entry.Bytes...)
	c.items[key] = entry
	c.bytes += size
}

func (c *DownloadedMedia) DoSingleflight(key string, fn func() error) error {
	c.sfMu.Lock()
	if call, ok := c.inFlight[key]; ok {
		c.sfMu.Unlock()
		<-call.done
		return call.err
	}
	call := &inflightCall{done: make(chan struct{})}
	c.inFlight[key] = call
	c.sfMu.Unlock()

	call.err = fn()

	c.sfMu.Lock()
	delete(c.inFlight, key)
	close(call.done)
	c.sfMu.Unlock()
	return call.err
}
