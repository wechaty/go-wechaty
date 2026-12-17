package puppetlinux

import (
	"context"
	"testing"
	"time"

	qrgen "github.com/skip2/go-qrcode"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

type fakeExtendedRuntime struct {
	fakeRuntime

	announcement string
	qrResult     driver.RoomQRCodeResult
	labels       []driver.ContactLabel
	contactTags  map[string][]uint32
	nextLabelID  uint32

	sentCardContact string
	sentLocation    driver.LocationInput
	forwardedXML    string
}

func (f *fakeExtendedRuntime) SetRoomAnnouncement(_ context.Context, _, text string) (driver.RoomMutationReceipt, error) {
	f.announcement = text
	return driver.RoomMutationReceipt{Accepted: true}, nil
}

func (f *fakeExtendedRuntime) RoomQRCode(_ context.Context, _ string) (driver.RoomQRCodeResult, error) {
	return f.qrResult, nil
}

func (f *fakeExtendedRuntime) SendContactCard(_ context.Context, _, contactID string, _ driver.SendOptions) (driver.SendReceipt, string, error) {
	f.sentCardContact = contactID
	xmlStr := `<?xml version="1.0"?><msg username="` + contactID + `" nickname="Card User" />`
	return driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("8101"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}, xmlStr, nil
}

func (f *fakeExtendedRuntime) SendLocation(_ context.Context, _ string, loc driver.LocationInput, _ driver.SendOptions) (driver.SendReceipt, string, error) {
	f.sentLocation = loc
	xmlStr := `<msg><location x="22.285520" y="114.157690" scale="15" label="` + loc.Address + `" poiname="` + loc.Name + `" /></msg>`
	return driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("8102"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}, xmlStr, nil
}

func (f *fakeExtendedRuntime) ForwardAppMessage(_ context.Context, _, rawXML string, _ driver.SendOptions) (driver.AppSendReceipt, string, error) {
	f.forwardedXML = rawXML
	return driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("8103"),
		ClientIDMatches: true,
	}, rawXML, nil
}

func (f *fakeExtendedRuntime) ListContactLabels(_ context.Context) ([]driver.ContactLabel, error) {
	return append([]driver.ContactLabel(nil), f.labels...), nil
}

func (f *fakeExtendedRuntime) ContactLabelIDs(_ context.Context, contactID string) ([]uint32, error) {
	return append([]uint32(nil), f.contactTags[contactID]...), nil
}

func (f *fakeExtendedRuntime) AddContactLabel(_ context.Context, name string) (driver.ContactLabel, error) {
	f.nextLabelID++
	label := driver.ContactLabel{ID: f.nextLabelID, Name: name}
	f.labels = append(f.labels, label)
	return label, nil
}

func (f *fakeExtendedRuntime) DeleteContactLabel(_ context.Context, labelID uint32) error {
	out := f.labels[:0]
	for _, l := range f.labels {
		if l.ID != labelID {
			out = append(out, l)
		}
	}
	f.labels = out
	return nil
}

func (f *fakeExtendedRuntime) SetContactLabels(_ context.Context, contactID string, labelIDs []uint32) error {
	if f.contactTags == nil {
		f.contactTags = make(map[string][]uint32)
	}
	f.contactTags[contactID] = append([]uint32(nil), labelIDs...)
	return nil
}

func TestPhase4ExtendedWechatyMethods(t *testing.T) {
	qrPNG, err := qrgen.Encode("https://weixin.qq.com/g/decoded_from_png", qrgen.Medium, 256)
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeExtendedRuntime{
		qrResult:    driver.RoomQRCodeResult{Image: qrPNG},
		labels:      []driver.ContactLabel{{ID: 1, Name: "Friends"}},
		contactTags: map[string][]uint32{"alice": {1}},
		nextLabelID: 10,
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	// 1. Non-empty SetRoomAnnounce + RoomAnnounce readback
	if err := p.SetRoomAnnounce("room@chatroom", "Sprint review at 3pm"); err != nil {
		t.Fatalf("SetRoomAnnounce: %v", err)
	}
	if rt.announcement != "Sprint review at 3pm" {
		t.Fatalf("announcement = %q", rt.announcement)
	}
	if got, err := p.RoomAnnounce("room@chatroom"); err != nil || got != "Sprint review at 3pm" {
		t.Fatalf("RoomAnnounce = %q, %v", got, err)
	}

	// 2. RoomQRCode decoded from PNG fallback AND direct URL
	qrURL, err := p.RoomQRCode("room@chatroom")
	if err != nil || qrURL != "https://weixin.qq.com/g/decoded_from_png" {
		t.Fatalf("RoomQRCode (PNG) = %q, %v", qrURL, err)
	}
	rt.qrResult = driver.RoomQRCodeResult{URL: "https://weixin.qq.com/g/direct"}
	if qrURL, err := p.RoomQRCode("room@chatroom"); err != nil || qrURL != "https://weixin.qq.com/g/direct" {
		t.Fatalf("RoomQRCode (URL) = %q, %v", qrURL, err)
	}

	// 3. MessageSendContact & MessageSendLocation
	cardID, err := p.MessageSendContact("bob", "alice")
	if err != nil || cardID == "" || rt.sentCardContact != "alice" {
		t.Fatalf("MessageSendContact = %q, %v", cardID, err)
	}
	locID, err := p.MessageSendLocation("bob", &schemas.LocationPayload{
		Latitude: 22.28552, Longitude: 114.15769, Name: "Central", Address: "Hong Kong",
	})
	if err != nil || locID == "" || rt.sentLocation.Name != "Central" {
		t.Fatalf("MessageSendLocation = %q, %v", locID, err)
	}

	// 4. TagContactList / Add / Remove / Delete
	allTags, err := p.TagContactList("")
	if err != nil || len(allTags) != 1 || allTags[0] != "Friends" {
		t.Fatalf("TagContactList('') = %v, %v", allTags, err)
	}
	if err := p.TagContactAdd("VIP", "alice"); err != nil {
		t.Fatalf("TagContactAdd: %v", err)
	}
	aliceTags, err := p.TagContactList("alice")
	if err != nil || len(aliceTags) != 2 || aliceTags[0] != "Friends" || aliceTags[1] != "VIP" {
		t.Fatalf("TagContactList('alice') = %v, %v", aliceTags, err)
	}
	if err := p.TagContactRemove("Friends", "alice"); err != nil {
		t.Fatalf("TagContactRemove: %v", err)
	}
	aliceTags, _ = p.TagContactList("alice")
	if len(aliceTags) != 1 || aliceTags[0] != "VIP" {
		t.Fatalf("after remove = %v", aliceTags)
	}
	if err := p.TagContactDelete("VIP"); err != nil {
		t.Fatalf("TagContactDelete: %v", err)
	}

	// 5. Subtype 57 ReferMessage parsing + native AppMsg forwarding
	quoteXML := `<msg><appmsg><title>Sounds great!</title><type>57</type><refermsg><type>1</type><svrid>55555</svrid><fromusr>room@chatroom</fromusr><chatusr>alice</chatusr><displayname>Alice</displayname><content>Lunch at noon?</content><createtime>1700000000</createtime></refermsg></appmsg></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer: "room@chatroom", SenderID: syncString("bob"), Type: 49, Text: &quoteXML,
		CreatedAt: time.Unix(1700000010, 0), DedupeKey: "quote-1",
	})
	msgs := p.store.list()
	qMsg := msgs[len(msgs)-1]
	qPayload, err := p.MessageRawPayload(qMsg.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if qPayload.Type != schemas.MessageTypeText || qPayload.Text != "Sounds great!" || qPayload.ReferMessage == nil ||
		qPayload.ReferMessage.SourceMsgID != "55555" || qPayload.ReferMessage.TalkerId != "alice" ||
		qPayload.ReferMessage.RoomId != "room@chatroom" || qPayload.ReferMessage.Content != "Lunch at noon?" {
		t.Fatalf("quote payload = %+v, refer = %+v", qPayload, qPayload.ReferMessage)
	}

	historyXML := `<msg><appmsg><title>Chat History</title><type>19</type><des>2 messages</des></appmsg></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), Type: 49, Text: &historyXML,
		CreatedAt: time.Unix(1700000020, 0), DedupeKey: "hist-1",
	})
	hMsg := p.store.list()[len(p.store.list())-1]
	fwdID, err := p.MessageForward("bob", hMsg.ID.String())
	if err != nil || fwdID == "" || rt.forwardedXML != historyXML {
		t.Fatalf("MessageForward appmsg = %q, xml=%q, err=%v", fwdID, rt.forwardedXML, err)
	}
}
