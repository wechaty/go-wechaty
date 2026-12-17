package puppetlinux

import (
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func TestSyncCardAndLocationContent(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	sender := "alice"
	card := `<msg><appmsg><type>5</type><title>Synced card</title>` +
		`<url>https://example.invalid/synced</url></appmsg></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      sender,
		SenderID:  &sender,
		Type:      49,
		Text:      &card,
		CreatedAt: time.Unix(1700000000, 0),
		DedupeKey: "server:alice:1",
	})
	cardID := p.store.list()[0].ID.String()
	payload, err := p.MessageURL(cardID)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Title != "Synced card" || payload.Url != "https://example.invalid/synced" {
		t.Fatalf("card = %+v", payload)
	}

	location := `<msg><location x="1.5" y="2.5" poiname="Synced pin"/></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      "bob",
		Type:      48,
		Text:      &location,
		CreatedAt: time.Unix(1700000001, 0),
		DedupeKey: "server:bob:2",
	})
	locationID := p.store.list()[1].ID.String()
	pin, err := p.MessageLocation(locationID)
	if err != nil {
		t.Fatal(err)
	}
	if pin.Latitude != 1.5 || pin.Longitude != 2.5 || pin.Name != "Synced pin" {
		t.Fatalf("location = %+v", pin)
	}

	image := `<msg><img aeskey="synthetic"/></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      "bob",
		Type:      3,
		Text:      &image,
		CreatedAt: time.Unix(1700000002, 0),
		DedupeKey: "server:bob:3",
	})
	imageMessage := p.store.list()[2]
	if imageMessage.Content.Text != nil {
		t.Fatalf("image content retained: %+v", imageMessage.Content)
	}
}
