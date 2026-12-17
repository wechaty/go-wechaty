package cache

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func TestCachesAndSingleflight(t *testing.T) {
	// OutboxMedia FIFO eviction
	om := NewOutboxMedia(10)
	om.Put("m1", OutboxMediaEntry{Name: "a.bin", Data: []byte("12345")})
	om.Put("m2", OutboxMediaEntry{Name: "b.bin", Data: []byte("67890")})
	om.Put("m3", OutboxMediaEntry{Name: "c.bin", Data: []byte("abc")})
	if _, ok := om.Get("m1"); ok {
		t.Fatal("expected m1 evicted")
	}
	if e, ok := om.Get("m3"); !ok || string(e.Data) != "abc" {
		t.Fatalf("m3 = %+v, %v", e, ok)
	}

	// OutboxRecall bounds
	or := NewOutboxRecall(2)
	or.Put("r1", driver.RecallRequest{ServerMessageID: "1"})
	or.Put("r2", driver.RecallRequest{ServerMessageID: "2"})
	or.Put("r3", driver.RecallRequest{ServerMessageID: "3"})
	if _, ok := or.Get("r1"); ok {
		t.Fatal("expected r1 evicted")
	}
	if req, ok := or.Get("r3"); !ok || req.ServerMessageID != "3" {
		t.Fatalf("r3 = %+v, %v", req, ok)
	}

	// Overlay
	ov := NewOverlay()
	ov.RecordCreated("1@chatroom", "Topic1", []string{"a", "b"})
	ov.RecordMembers("1@chatroom", []string{"c"}, true)
	ov.RecordMembers("1@chatroom", []string{"a"}, false)
	ov.RecordAlias("a", "AliceAlias")
	if room, ok := ov.Room("1@chatroom"); !ok || len(room.Members) != 2 || room.Topic != "Topic1" {
		t.Fatalf("overlay room = %+v, %v", room, ok)
	}
	if alias, ok := ov.Alias("a"); !ok || alias != "AliceAlias" {
		t.Fatalf("alias = %q, %v", alias, ok)
	}

	// Observed
	obs := NewObserved()
	obs.TouchContact("wxid_a", "Alice")
	obs.TouchRoom("1@chatroom", "Group", "wxid_a")
	if c, ok := obs.Contact("wxid_a"); !ok || c.Name != "Alice" {
		t.Fatalf("observed contact = %+v, %v", c, ok)
	}
	if topic, members, ok := obs.Room("1@chatroom"); !ok || topic != "Group" || len(members) != 1 {
		t.Fatalf("observed room = %q, %v, %v", topic, members, ok)
	}

	// DownloadedMedia + Singleflight + Private XML
	dm := NewDownloadedMedia()
	dm.PutXML("msg1", "<msg><img aeskey=\"secret\"/></msg>")
	if raw, ok := dm.GetXML("msg1"); !ok || raw == "" {
		t.Fatal("expected stored XML")
	}
	var calls int32
	var wg sync.WaitGroup
	entered := make(chan struct{}, 4)
	gate := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = dm.DoSingleflight("k1", func() error {
				atomic.AddInt32(&calls, 1)
				entered <- struct{}{}
				<-gate
				dm.Put("k1", model.CachedBytes{Bytes: []byte("img"), MediaType: "image/jpeg"})
				return nil
			})
		}()
	}
	<-entered
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected 1 singleflight execution, got %d", atomic.LoadInt32(&calls))
	}
	if got, ok := dm.Get("k1"); !ok || string(got.Bytes) != "img" {
		t.Fatalf("cached media = %+v, %v", got, ok)
	}
}
