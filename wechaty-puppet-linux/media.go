package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/cache"
)

type downloadedMediaCache struct {
	inner *cache.DownloadedMedia
}

func newDownloadedMediaCache() *downloadedMediaCache {
	return &downloadedMediaCache{inner: cache.NewDownloadedMedia()}
}

func (c *downloadedMediaCache) clear() {
	if c != nil {
		c.inner.Clear()
	}
}

func (c *downloadedMediaCache) putXML(msgID, rawXML string) {
	if c != nil {
		c.inner.PutXML(msgID, rawXML)
	}
}

func (c *downloadedMediaCache) getXML(msgID string) (string, bool) {
	if c == nil {
		return "", false
	}
	return c.inner.GetXML(msgID)
}

func (c *downloadedMediaCache) get(key string) (model.CachedBytes, bool) {
	if c == nil {
		return model.CachedBytes{}, false
	}
	return c.inner.Get(key)
}

func (c *downloadedMediaCache) put(key string, entry model.CachedBytes) {
	if c != nil {
		c.inner.Put(key, entry)
	}
}

func (c *downloadedMediaCache) doSingleflight(key string, fn func() error) error {
	return c.inner.DoSingleflight(key, fn)
}

func (p *PuppetLinux) mediaDownloadSession() (driver.MediaSession, time.Duration, bool) {
	p.mu.Lock()
	session := p.session
	timeout := p.opts.MediaTimeout
	p.mu.Unlock()
	if session == nil {
		return nil, 0, false
	}
	ms, ok := session.(driver.MediaSession)
	if !ok {
		return nil, 0, false
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return ms, timeout, true
}

func (p *PuppetLinux) lookupStoredMessage(id string) (model.Message, bool) {
	if p.store != nil {
		if msg, ok := p.store.get(id); ok {
			return msg, true
		}
	}
	if p.profile != nil {
		if mid, err := model.ParseMessageID(id); err == nil {
			if msg, err := p.profile.Message(mid); err == nil {
				return msg, true
			}
		}
	}
	return model.Message{}, false
}

func (p *PuppetLinux) messageMediaXML(id string, msg model.Message) string {
	if raw, ok := p.mediaCache.getXML(id); ok && raw != "" {
		return raw
	}
	if msg.Content.Text != nil {
		return *msg.Content.Text
	}
	return ""
}

func (p *PuppetLinux) downloadImageOnline(id string, quality model.ImageQuality) (*filebox.FileBox, error) {
	msg, ok := p.lookupStoredMessage(id)
	if !ok || msg.Type != 3 {
		return nil, ErrUnsupported
	}
	rawXML := p.messageMediaXML(id, msg)
	if rawXML == "" {
		return nil, ErrUnsupported
	}
	ms, timeout, ok := p.mediaDownloadSession()
	if !ok {
		return nil, ErrUnsupported
	}
	cacheKey := fmt.Sprintf("img:%s:%d", id, quality)
	if cached, hit := p.mediaCache.get(cacheKey); hit {
		return mediaFileBox(cached, "image")
	}
	err := p.mediaCache.doSingleflight(cacheKey, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		got, err := ms.DownloadImage(ctx, rawXML, quality)
		if err != nil {
			return err
		}
		p.mediaCache.put(cacheKey, got)
		return nil
	})
	if err != nil {
		return nil, mapProfileErr(err)
	}
	cached, hit := p.mediaCache.get(cacheKey)
	if !hit {
		return nil, ErrNotFound
	}
	return mediaFileBox(cached, "image")
}

func (p *PuppetLinux) downloadMessageFileOnline(id string) (*filebox.FileBox, error) {
	msg, ok := p.lookupStoredMessage(id)
	if !ok {
		return nil, ErrUnsupported
	}
	rawXML := p.messageMediaXML(id, msg)
	if rawXML == "" {
		return nil, ErrUnsupported
	}
	ms, timeout, ok := p.mediaDownloadSession()
	if !ok {
		return nil, ErrUnsupported
	}
	cacheKey := "file:" + id
	if cached, hit := p.mediaCache.get(cacheKey); hit {
		return fileBoxForMessageMedia(msg, cached)
	}
	var downloadErr error
	switch msg.Type {
	case 3:
		return p.downloadImageOnline(id, model.ImageQualityBest)
	case 34:
		serverID := ""
		if msg.ServerID != nil {
			serverID = *msg.ServerID
		}
		downloadErr = p.mediaCache.doSingleflight(cacheKey, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			got, err := ms.DownloadVoice(ctx, serverID, rawXML)
			if err != nil {
				return err
			}
			p.mediaCache.put(cacheKey, got)
			return nil
		})
	case 43:
		downloadErr = p.mediaCache.doSingleflight(cacheKey, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			got, err := ms.DownloadVideo(ctx, rawXML)
			if err != nil {
				return err
			}
			p.mediaCache.put(cacheKey, got)
			return nil
		})
	case 49:
		if mapMessageTypeForMessage(msg) != schemas.MessageTypeAttachment {
			return nil, ErrUnsupported
		}
		downloadErr = p.mediaCache.doSingleflight(cacheKey, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			got, err := ms.DownloadFile(ctx, rawXML)
			if err != nil {
				return err
			}
			p.mediaCache.put(cacheKey, got)
			return nil
		})
	default:
		return nil, ErrUnsupported
	}
	if downloadErr != nil {
		return nil, mapProfileErr(downloadErr)
	}
	cached, hit := p.mediaCache.get(cacheKey)
	if !hit {
		return nil, ErrNotFound
	}
	return fileBoxForMessageMedia(msg, cached)
}

func fileBoxForMessageMedia(msg model.Message, cached model.CachedBytes) (*filebox.FileBox, error) {
	switch msg.Type {
	case 3:
		return mediaFileBox(cached, "image")
	case 34:
		return namedFileBox(cached, "voice.sil")
	case 43:
		return namedFileBox(cached, "video.mp4")
	case 49:
		return namedFileBox(cached, "file.bin")
	default:
		return nil, errors.New("unsupported media message type")
	}
}
