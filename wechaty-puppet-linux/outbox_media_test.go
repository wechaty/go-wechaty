package puppetlinux

import (
	"bytes"
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func TestOutboxMediaStore(t *testing.T) {
	store := newOutboxMediaStore(5)
	store.put("a", outboxMedia{data: []byte("aa"), name: "a.bin"})
	store.put("b", outboxMedia{data: []byte("bbbb"), name: "b.bin"})
	if _, ok := store.get("a"); ok {
		t.Fatal("oldest entry was not evicted")
	}
	if media, ok := store.get("b"); !ok || string(media.data) != "bbbb" || media.name != "b.bin" {
		t.Fatalf("b = %+v, %t", media, ok)
	}
	store.put("big", outboxMedia{data: []byte("123456"), name: "big.bin"})
	if _, ok := store.get("big"); ok {
		t.Fatal("oversized entry was stored")
	}
	store.put("b", outboxMedia{data: []byte("changed"), name: "changed.bin"})
	if media, _ := store.get("b"); string(media.data) != "bbbb" {
		t.Fatalf("duplicate replaced entry: %+v", media)
	}
	store.clear()
	if _, ok := store.get("b"); ok {
		t.Fatal("clear retained entries")
	}
}

func TestMessageFileOutboxMedia(t *testing.T) {
	runtime := &fakeRuntime{
		fileResult: driver.FileSendReceipt{
			AppSendReceipt: driver.AppSendReceipt{
				Accepted:        true,
				ServerMessageID: syncString("1"),
				ClientIDMatches: true,
			},
			Content: "<appmsg/>",
		},
		imageResult: driver.ImageSendReceipt{
			AppSendReceipt: driver.AppSendReceipt{
				Accepted:        true,
				ServerMessageID: syncString("2"),
				ClientIDMatches: true,
			},
			Content: "<msg><img/></msg>",
		},
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	fileData := []byte("attachment data")
	fileID, err := p.MessageSendFile("alice", fileTestBox(t, "report.txt", fileData))
	if err != nil {
		t.Fatal(err)
	}
	box, err := p.MessageFile(fileID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := box.ToBytes()
	if err != nil || !bytes.Equal(data, fileData) || box.Name != "report.txt" {
		t.Fatalf("file box = %q, %q, %v", data, box.Name, err)
	}

	imageData := testImagePayload(t, "jpeg", 20, 10)
	imageID, err := p.MessageSendFile("alice", fileTestBox(t, "photo.jpg", imageData))
	if err != nil {
		t.Fatal(err)
	}
	box, err = p.MessageFile(imageID)
	if err != nil {
		t.Fatal(err)
	}
	data, err = box.ToBytes()
	if err != nil || !bytes.Equal(data, imageData) || box.Name != "photo.jpg" {
		t.Fatalf("image box = %d bytes, %q, %v", len(data), box.Name, err)
	}

	p.Stop()
	if _, err := p.MessageFile(fileID); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("stopped cache = %v", err)
	}
}
