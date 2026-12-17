package puppetlinux

import (
	"context"
	"errors"
	"math"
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
	roomQRErr    error
	labels       []driver.ContactLabel
	contactTags  map[string][]uint32
	nextLabelID  uint32

	sentCardContact string
	cardReceipt     *driver.SendReceipt
	cardErr         error

	sentLocation driver.LocationInput
	locReceipt   *driver.SendReceipt
	locErr       error

	forwardedXML   string
	forwardReceipt *driver.AppSendReceipt
	forwardErr     error
}

func (f *fakeExtendedRuntime) SetRoomAnnouncement(_ context.Context, _, text string) (driver.RoomMutationReceipt, error) {
	f.announcement = text
	return driver.RoomMutationReceipt{Accepted: true}, nil
}

func (f *fakeExtendedRuntime) RoomQRCode(_ context.Context, _ string) (driver.RoomQRCodeResult, error) {
	if f.roomQRErr != nil {
		return driver.RoomQRCodeResult{}, f.roomQRErr
	}
	return f.qrResult, nil
}

func (f *fakeExtendedRuntime) SendContactCard(_ context.Context, _, contactID string, _ driver.SendOptions) (driver.SendReceipt, string, error) {
	f.sentCardContact = contactID
	if f.cardErr != nil {
		return driver.SendReceipt{}, "", f.cardErr
	}
	xmlStr := `<?xml version="1.0"?><msg username="` + contactID + `" nickname="Card User" />`
	if f.cardReceipt != nil {
		return *f.cardReceipt, xmlStr, nil
	}
	return driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("8101"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}, xmlStr, nil
}

func (f *fakeExtendedRuntime) SendLocation(_ context.Context, _ string, loc driver.LocationInput, _ driver.SendOptions) (driver.SendReceipt, string, error) {
	f.sentLocation = loc
	if f.locErr != nil {
		return driver.SendReceipt{}, "", f.locErr
	}
	xmlStr := `<msg><location x="22.285520" y="114.157690" scale="15" label="` + loc.Address + `" poiname="` + loc.Name + `" /></msg>`
	if f.locReceipt != nil {
		return *f.locReceipt, xmlStr, nil
	}
	return driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("8102"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}, xmlStr, nil
}

func (f *fakeExtendedRuntime) ForwardAppMessage(_ context.Context, _, rawXML string, _ driver.SendOptions) (driver.AppSendReceipt, string, error) {
	f.forwardedXML = rawXML
	if f.forwardErr != nil {
		return driver.AppSendReceipt{}, "", f.forwardErr
	}
	if f.forwardReceipt != nil {
		return *f.forwardReceipt, rawXML, nil
	}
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

func TestExtendedValidationErrorsAndRejections(t *testing.T) {
	t.Run("non-extended session returns ErrUnsupported", func(t *testing.T) {
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: &fakeRuntime{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.RoomQRCode("room@chatroom"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("RoomQRCode err = %v, want ErrUnsupported", err)
		}
		if _, err := p.MessageSendContact("bob", "alice"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("MessageSendContact err = %v, want ErrUnsupported", err)
		}
		if _, err := p.MessageSendLocation("bob", &schemas.LocationPayload{Latitude: 1, Longitude: 2}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("MessageSendLocation err = %v, want ErrUnsupported", err)
		}
		if _, err := p.TagContactList(""); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("TagContactList err = %v, want ErrUnsupported", err)
		}
		if err := p.TagContactAdd("VIP", "alice"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("TagContactAdd err = %v, want ErrUnsupported", err)
		}
		if err := p.TagContactRemove("VIP", "alice"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("TagContactRemove err = %v, want ErrUnsupported", err)
		}
		if err := p.TagContactDelete("VIP"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("TagContactDelete err = %v, want ErrUnsupported", err)
		}
	})

	t.Run("RoomQRCode validation and errors", func(t *testing.T) {
		rt := &fakeExtendedRuntime{}
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.RoomQRCode("alice"); err == nil {
			t.Fatal("RoomQRCode(non-room) err = nil, want error")
		}
		if _, err := p.RoomQRCode("room@chatroom"); err == nil {
			t.Fatal("RoomQRCode(empty) err = nil, want error")
		}
		rt.qrResult = driver.RoomQRCodeResult{Image: []byte("not-a-png")}
		if _, err := p.RoomQRCode("room@chatroom"); err == nil {
			t.Fatal("RoomQRCode(corrupt PNG) err = nil, want error")
		}
		rt.roomQRErr = errors.New("cgi 168 failed")
		if _, err := p.RoomQRCode("room@chatroom"); err == nil || !errors.Is(err, rt.roomQRErr) {
			t.Fatalf("RoomQRCode(rpc error) = %v, want %v", err, rt.roomQRErr)
		}
	})

	t.Run("MessageSendContact and MessageSendLocation validation and receipt mapping", func(t *testing.T) {
		rt := &fakeExtendedRuntime{}
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.MessageSendContact("", "alice"); err == nil {
			t.Fatal("empty contact dest err = nil")
		}
		if _, err := p.MessageSendContact("bob", ""); err == nil {
			t.Fatal("empty contact ID err = nil")
		}
		if _, err := p.MessageSendLocation("", &schemas.LocationPayload{Latitude: 1, Longitude: 2}); err == nil {
			t.Fatal("empty location dest err = nil")
		}
		if _, err := p.MessageSendLocation("bob", nil); err == nil {
			t.Fatal("nil location payload err = nil")
		}
		invalidLocs := []*schemas.LocationPayload{
			{Latitude: math.NaN(), Longitude: 0},
			{Latitude: 0, Longitude: math.Inf(1)},
			{Latitude: 95, Longitude: 0},
			{Latitude: 0, Longitude: -185},
		}
		for _, loc := range invalidLocs {
			if _, err := p.MessageSendLocation("bob", loc); err == nil {
				t.Fatalf("expected error for invalid coordinates %+v", loc)
			}
		}

		itemCode := int32(-99)
		cases := []struct {
			name    string
			err     error
			receipt *driver.SendReceipt
			check   func(t *testing.T, err error)
		}{
			{
				name: "session stopped",
				err:  driver.ErrSessionStopped,
				check: func(t *testing.T, err error) {
					if !errors.Is(err, driver.ErrSessionStopped) {
						t.Fatalf("err = %v, want ErrSessionStopped", err)
					}
				},
			},
			{
				name: "service rejected error",
				err:  &driver.ServiceRejected{Service: "newsendmsg", Code: -77},
				check: func(t *testing.T, err error) {
					var rejected *driver.ServiceRejected
					if !errors.As(err, &rejected) || rejected.Code != -77 {
						t.Fatalf("err = %v, want ServiceRejected(-77)", err)
					}
				},
			},
			{
				name: "transport error",
				err:  errors.New("broken pipe"),
				check: func(t *testing.T, err error) {
					if !errors.Is(err, ErrSendUncertain) {
						t.Fatalf("err = %v, want ErrSendUncertain", err)
					}
				},
			},
			{
				name:    "rejected outer code",
				receipt: &driver.SendReceipt{Accepted: false, OuterCode: -12},
				check: func(t *testing.T, err error) {
					var rejected *driver.ServiceRejected
					if !errors.As(err, &rejected) || rejected.Code != -12 {
						t.Fatalf("err = %v, want ServiceRejected(-12)", err)
					}
				},
			},
			{
				name:    "rejected item code overrides outer code",
				receipt: &driver.SendReceipt{Accepted: false, OuterCode: -12, ItemCode: &itemCode},
				check: func(t *testing.T, err error) {
					var rejected *driver.ServiceRejected
					if !errors.As(err, &rejected) || rejected.Code != -99 {
						t.Fatalf("err = %v, want ServiceRejected(-99)", err)
					}
				},
			},
			{
				name:    "nil server ID",
				receipt: &driver.SendReceipt{Accepted: true, ReturnedDestinationMatches: true, ReturnedClientIDMatches: true},
				check: func(t *testing.T, err error) {
					if !errors.Is(err, ErrSendUncertain) {
						t.Fatalf("err = %v, want ErrSendUncertain", err)
					}
				},
			},
			{
				name:    "destination mismatch",
				receipt: &driver.SendReceipt{Accepted: true, ServerMessageID: syncString("1"), ReturnedDestinationMatches: false, ReturnedClientIDMatches: true},
				check: func(t *testing.T, err error) {
					if !errors.Is(err, ErrSendUncertain) {
						t.Fatalf("err = %v, want ErrSendUncertain", err)
					}
				},
			},
			{
				name:    "client ID mismatch",
				receipt: &driver.SendReceipt{Accepted: true, ServerMessageID: syncString("1"), ReturnedDestinationMatches: true, ReturnedClientIDMatches: false},
				check: func(t *testing.T, err error) {
					if !errors.Is(err, ErrSendUncertain) {
						t.Fatalf("err = %v, want ErrSendUncertain", err)
					}
				},
			},
		}
		validLoc := &schemas.LocationPayload{Latitude: 22.28, Longitude: 114.15, Name: "Central", Address: "HK"}
		for _, tc := range cases {
			tc := tc
			t.Run("contact/"+tc.name, func(t *testing.T) {
				rt.cardErr = tc.err
				rt.cardReceipt = tc.receipt
				_, err := p.MessageSendContact("bob", "alice")
				if err == nil {
					t.Fatal("MessageSendContact err = nil")
				}
				tc.check(t, err)
			})
			t.Run("location/"+tc.name, func(t *testing.T) {
				rt.locErr = tc.err
				rt.locReceipt = tc.receipt
				_, err := p.MessageSendLocation("bob", validLoc)
				if err == nil {
					t.Fatal("MessageSendLocation err = nil")
				}
				tc.check(t, err)
			})
		}
	})

	t.Run("tag edge cases", func(t *testing.T) {
		rt := &fakeExtendedRuntime{
			labels:      []driver.ContactLabel{{ID: 1, Name: "Friends"}, {ID: 2, Name: "Work"}},
			contactTags: map[string][]uint32{"alice": {1, 999}},
		}
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
		if err != nil {
			t.Fatal(err)
		}

		// Empty validation errors.
		if err := p.TagContactAdd("  ", "alice"); err == nil {
			t.Fatal("TagContactAdd blank tag err = nil")
		}
		if err := p.TagContactAdd("VIP", ""); err == nil {
			t.Fatal("TagContactAdd empty contact err = nil")
		}
		if err := p.TagContactRemove("  ", "alice"); err == nil {
			t.Fatal("TagContactRemove blank tag err = nil")
		}
		if err := p.TagContactRemove("VIP", ""); err == nil {
			t.Fatal("TagContactRemove empty contact err = nil")
		}
		if err := p.TagContactDelete("  "); err == nil {
			t.Fatal("TagContactDelete blank tag err = nil")
		}

		// Unknown label ID 999 should be skipped cleanly in TagContactList.
		aliceTags, err := p.TagContactList("alice")
		if err != nil || len(aliceTags) != 1 || aliceTags[0] != "Friends" {
			t.Fatalf("TagContactList('alice') = (%v, %v), want [Friends]", aliceTags, err)
		}

		// Idempotent add when tag already assigned.
		if err := p.TagContactAdd("Friends", "alice"); err != nil {
			t.Fatalf("idempotent TagContactAdd err = %v", err)
		}

		// Remove non-existent label name and unassigned existing label are both no-ops.
		if err := p.TagContactRemove("NonExistentTag", "alice"); err != nil {
			t.Fatalf("TagContactRemove(missing tag) err = %v", err)
		}
		if err := p.TagContactRemove("Work", "alice"); err != nil {
			t.Fatalf("TagContactRemove(unassigned tag) err = %v", err)
		}

		// Delete missing tag returns ErrNotFound.
		if err := p.TagContactDelete("NonExistentTag"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("TagContactDelete(missing) = %v, want ErrNotFound", err)
		}
	})
}
