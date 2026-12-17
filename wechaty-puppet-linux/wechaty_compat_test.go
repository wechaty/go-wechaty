package puppetlinux

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	"github.com/wechaty/go-wechaty/wechaty/user"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func testWechaty(t *testing.T, p *PuppetLinux) *wechaty.Wechaty {
	t.Helper()
	name := filepath.Join(t.TempDir(), "bot")
	return wechaty.NewWechaty(wechaty.WithPuppet(p), wechaty.WithName(name))
}

func makeCompatJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestWechatyOnlineMessagePipeline verifies DM, room, mentions, URL cards,
// Say, Forward (without stack overflow), and outbox Recall end-to-end through
// go-wechaty without any desktop profile snapshot.
func TestWechatyOnlineMessagePipeline(t *testing.T) {
	account := newTestSession()
	account.sendResult = driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("70001"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}
	account.appResult = driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("70002"),
		ClientIDMatches: true,
	}
	account.recallResult = driver.RecallReceipt{Accepted: true}

	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	w := testWechaty(t, p)

	msgs := make(chan *user.Message, 8)
	errs := make(chan error, 8)
	w.OnMessage(func(_ *wechaty.Context, msg *user.Message) {
		msgs <- msg
	})
	w.OnError(func(_ *wechaty.Context, err error) {
		errs <- err
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	// 1. Incoming direct message without Profile.
	dmText := "ping"
	p.handleSyncMessage(driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("60001"),
		Type:            1,
		Text:            &dmText,
		CreatedAt:       time.Unix(1700000100, 0),
		DedupeKey:       "dm-1",
	})
	select {
	case err := <-errs:
		t.Fatalf("unexpected error on DM: %v", err)
	case msg := <-msgs:
		if msg.Talker() == nil || msg.Talker().ID() != "alice" {
			t.Fatalf("DM talker = %v", msg.Talker())
		}
		if msg.Listener() == nil || msg.Listener().ID() != "wxid_synthetic" {
			t.Fatalf("DM listener = %v", msg.Listener())
		}
		if msg.Room() != nil {
			t.Fatalf("DM room = %v, want nil", msg.Room())
		}
		// Reply via go-wechaty Message.Say and verify ListenerId + outbox Recall.
		reply, err := msg.Say("pong")
		if err != nil {
			t.Fatalf("DM Say: %v", err)
		}
		if reply.Listener() == nil || reply.Listener().ID() != "alice" {
			t.Fatalf("outgoing DM listener = %v, want alice", reply.Listener())
		}
		recalled, err := reply.Recall()
		if err != nil || !recalled {
			t.Fatalf("outbox Recall = %t, %v", recalled, err)
		}
		// Forward must not recurse infinitely.
		if err := msg.Forward("carol"); err != nil {
			t.Fatalf("DM Forward: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DM message timeout")
	}

	// 2. Incoming room message with @mention.
	roomText := "@bot hello room"
	p.handleSyncMessage(driver.SyncMessage{
		Peer:            "room@chatroom",
		SenderID:        syncString("bob"),
		ServerMessageID: syncString("60002"),
		Type:            1,
		Text:            &roomText,
		Source:          "<msgsource><atuserlist>wxid_synthetic</atuserlist></msgsource>",
		CreatedAt:       time.Unix(1700000200, 0),
		DedupeKey:       "room-1",
	})
	select {
	case err := <-errs:
		t.Fatalf("unexpected error on room msg: %v", err)
	case msg := <-msgs:
		if msg.Room() == nil || msg.Room().ID() != "room@chatroom" {
			t.Fatalf("room = %v", msg.Room())
		}
		if msg.Listener() != nil {
			t.Fatalf("room Listener = %v, want nil", msg.Listener())
		}
		if !msg.MentionSelf() {
			t.Fatal("MentionSelf() = false, want true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("room message timeout")
	}

	// 3. Incoming URL link card (type 49 subtype 5) must expose MessageTypeURL and ToUrlLink().
	urlXML := `<msg><appmsg><title>Wechaty</title><des>SDK</des><type>5</type><url>https://wechaty.js.org/</url></appmsg></msg>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("60003"),
		Type:            49,
		Text:            &urlXML,
		CreatedAt:       time.Unix(1700000300, 0),
		DedupeKey:       "url-1",
	})
	select {
	case err := <-errs:
		t.Fatalf("unexpected error on URL msg: %v", err)
	case msg := <-msgs:
		if msg.Type() != schemas.MessageTypeURL {
			t.Fatalf("URL msg type = %v, want MessageTypeURL", msg.Type())
		}
		link, err := msg.ToUrlLink()
		if err != nil {
			t.Fatalf("ToUrlLink: %v", err)
		}
		if link.Title() != "Wechaty" || link.Url() != "https://wechaty.js.org/" {
			t.Fatalf("url link = %q / %q", link.Title(), link.Url())
		}
		if err := msg.Forward("carol"); err != nil {
			t.Fatalf("URL Forward: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("URL message timeout")
	}

	select {
	case err := <-errs:
		t.Fatalf("unexpected error event: %v", err)
	default:
	}
}

func TestWechatyOutboxImageAndForward(t *testing.T) {
	account := newTestSession()
	account.imageResult = driver.ImageSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("80001"),
			ClientIDMatches: true,
		},
		Content: `<msg><img aeskey="00112233445566778899aabbccddeeff" cdnmidimgurl="img-1"/></msg>`,
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	jpg := makeCompatJPEG(t)
	id, err := p.MessageSendFile("alice", filebox.FromStream(bytes.NewReader(jpg), filebox.WithName("pic.jpg")))
	if err != nil {
		t.Fatal(err)
	}
	box, err := p.MessageImage(id, schemas.ImageTypeHD)
	if err != nil {
		t.Fatalf("MessageImage outbox readback: %v", err)
	}
	got, err := box.ToBytes()
	if err != nil || !bytes.Equal(got, jpg) {
		t.Fatalf("outbox image bytes = %d/%d, err=%v", len(got), len(jpg), err)
	}
	fwdID, err := p.MessageForward("bob", id)
	if err != nil || fwdID == "" {
		t.Fatalf("image forward = %q, %v", fwdID, err)
	}
}

func TestWechatyOnlineFriendshipAndLogout(t *testing.T) {
	account := newTestSession()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	w := testWechaty(t, p)

	friendships := make(chan *user.Friendship, 4)
	logouts := make(chan string, 4)
	errs := make(chan error, 4)
	w.OnFriendship(func(_ *wechaty.Context, f *user.Friendship) {
		friendships <- f
	})
	w.OnLogout(func(_ *wechaty.Context, c *user.ContactSelf, _ string) {
		logouts <- c.ID()
	})
	w.OnError(func(_ *wechaty.Context, err error) {
		errs <- err
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}

	reqXML := `<msg fromusername="stranger_1" encryptusername="v3_stranger" content="hi!" scene="3" ticket="v4_secret" opcode="2"/>`
	p.handleSyncMessage(driver.SyncMessage{
		Peer:            "fmessage",
		SenderID:        syncString("stranger_1"),
		ServerMessageID: syncString("90001"),
		Type:            37,
		Text:            &reqXML,
		CreatedAt:       time.Unix(1700000400, 0),
		DedupeKey:       "friend-1",
	})
	select {
	case err := <-errs:
		t.Fatalf("unexpected error on friendship: %v", err)
	case f := <-friendships:
		if f.Contact().ID() != "stranger_1" || f.Hello() != "hi!" {
			t.Fatalf("friendship = %s / %q", f.Contact().ID(), f.Hello())
		}
		if err := f.Accept(); err != nil {
			t.Fatalf("friendship Accept: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("friendship event timeout")
	}

	if err := p.Logout(); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	select {
	case err := <-errs:
		t.Fatalf("unexpected error on logout: %v", err)
	case id := <-logouts:
		if id != "wxid_synthetic" {
			t.Fatalf("logout contact = %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("logout event timeout")
	}
	if p.SelfID() != "" {
		t.Fatalf("SelfID after logout = %q", p.SelfID())
	}
}

func TestDirtyPayloadCacheInvalidation(t *testing.T) {
	account := newTestSession()
	account.contactResult = driver.ContactMutationReceipt{Accepted: true}
	account.roomResult = driver.RoomMutationReceipt{Accepted: true, RoomID: "created@chatroom"}
	profile := newFakeProfile()

	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account, profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	// Prime base LRU cache for contact and room.
	beforeContact, err := p.ContactPayload("alice")
	if err != nil {
		t.Fatal(err)
	}
	if beforeContact.Alias == "New Alias" {
		t.Fatalf("unexpected initial alias %q", beforeContact.Alias)
	}
	if err := p.SetContactAlias("alice", "New Alias"); err != nil {
		t.Fatal(err)
	}
	afterContact, err := p.ContactPayload("alice")
	if err != nil || afterContact.Alias != "New Alias" {
		t.Fatalf("cached contact after SetContactAlias = %+v, %v", afterContact, err)
	}

	beforeRoom, err := p.RoomPayload("room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if beforeRoom.Topic == "Renamed Topic" {
		t.Fatalf("unexpected initial topic %q", beforeRoom.Topic)
	}
	if err := p.SetRoomTopic("room@chatroom", "Renamed Topic"); err != nil {
		t.Fatal(err)
	}
	afterRoom, err := p.RoomPayload("room@chatroom")
	if err != nil || afterRoom.Topic != "Renamed Topic" {
		t.Fatalf("cached room after SetRoomTopic = %+v, %v", afterRoom, err)
	}

	if err := p.RoomAdd("room@chatroom", "dave"); err != nil {
		t.Fatal(err)
	}
	afterAdd, err := p.RoomPayload("room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range afterAdd.MemberIdList {
		if m == "dave" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("cached room members after RoomAdd = %v, missing dave", afterAdd.MemberIdList)
	}
}
