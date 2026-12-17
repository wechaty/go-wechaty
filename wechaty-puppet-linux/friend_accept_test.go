package puppetlinux

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

const incomingFriendXML = `<msg fromusername="alice" encryptusername="opaque@stranger"` +
	` opcode="1" scene="3" ticket="ticket" content="hello"/>`

func rememberFriendSync(t *testing.T, p *PuppetLinux, text string, outgoing bool) {
	t.Helper()
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      "alice",
		SenderID:  syncString("alice"),
		Outgoing:  outgoing,
		Type:      37,
		Text:      &text,
		CreatedAt: time.Unix(1700000000, 0),
		DedupeKey: "server:alice:37",
	})
}

func TestFriendshipAccept(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	rememberFriendSync(t, p, incomingFriendXML, false)
	if err := p.FriendshipAccept("alice"); err != nil {
		t.Fatal(err)
	}
	if runtime.acceptCalls != 1 || runtime.acceptUser != "alice" ||
		runtime.acceptTicket != "ticket" || runtime.acceptScene != 3 {
		t.Fatalf("accept = %+v", runtime)
	}
	if err := p.FriendshipAccept("alice"); !errors.Is(err, ErrFriendRequestMissing) {
		t.Fatalf("second accept = %v", err)
	}
}

func TestFriendshipPayloadAndEvent(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 2)
	p.On(schemas.PuppetEventNameFriendship, func(i ...interface{}) {
		events <- i[0].(*schemas.EventFriendshipPayload).FriendshipID
	})
	rememberFriendSync(t, p, incomingFriendXML, false)
	select {
	case id := <-events:
		if id != "friendship:server:alice:37" {
			t.Fatalf("event ID = %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("friendship event timeout")
	}
	payload, err := p.FriendshipRawPayload("friendship:server:alice:37")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Id != "friendship:server:alice:37" || payload.ContactId != "alice" ||
		payload.Hello != "hello" || payload.Type != schemas.FriendshipTypeReceive ||
		payload.Scene != schemas.FriendshipSceneTypeWeiXin ||
		payload.Stranger != "opaque@stranger" || payload.Ticket != "" ||
		payload.Timestamp != 1700000000 {
		t.Fatalf("payload = %+v", payload)
	}
	if err := p.FriendshipAccept(payload.Id); err != nil {
		t.Fatal(err)
	}
	if runtime.acceptUser != "alice" || runtime.acceptTicket != "ticket" {
		t.Fatalf("accept = %+v", runtime)
	}
	if _, err := p.FriendshipRawPayload(payload.Id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("payload after accept = %v", err)
	}

	rememberFriendSync(t, p, incomingFriendXML, false)
	select {
	case <-events:
	case <-time.After(time.Second):
		t.Fatal("second friendship event timeout")
	}
}

func TestFriendshipAcceptIgnoresOutgoingAndMalformed(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	rememberFriendSync(t, p, incomingFriendXML, true)
	if err := p.FriendshipAccept("alice"); !errors.Is(err, ErrFriendRequestMissing) {
		t.Fatalf("outgoing accept = %v", err)
	}
	for _, text := range []string{
		`<msg fromusername="alice" opcode="7" scene="3" ticket="ticket" content="hi"/>`,
		`<msg fromusername="alice" opcode="1" scene="0" ticket="ticket" content="hi"/>`,
		`<msg fromusername="alice" opcode="1" scene="3" ticket="" content="hi"/>`,
		`<msg fromusername="alice" opcode="1" scene="3" ticket="ticket"/>`,
		`<!DOCTYPE msg><msg fromusername="alice" opcode="1" scene="3" ticket="ticket" content="hi"/>`,
	} {
		rememberFriendSync(t, p, text, false)
		if err := p.FriendshipAccept("alice"); !errors.Is(err, ErrFriendRequestMissing) {
			t.Fatalf("malformed request accepted: %q = %v", text, err)
		}
	}
	if runtime.acceptCalls != 0 {
		t.Fatalf("accept calls = %d", runtime.acceptCalls)
	}
}

func TestFriendshipAcceptOutcomes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"service rejection", &driver.ServiceRejected{Service: "contact", Code: 5}, nil},
		{"stopped", driver.ErrSessionStopped, driver.ErrSessionStopped},
		{"transport", errors.New("transport"), ErrFriendRequestUncertain},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{acceptErr: c.err}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			rememberFriendSync(t, p, incomingFriendXML, false)
			err = p.FriendshipAccept("alice")
			if c.want != nil {
				if !errors.Is(err, c.want) {
					t.Fatalf("error = %v, want %v", err, c.want)
				}
			} else {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != 5 {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.acceptCalls != 1 {
				t.Fatalf("accept calls = %d", runtime.acceptCalls)
			}
		})
	}
}

func TestFriendshipAcceptExpiredAndNoRuntime(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	p.friendMu.Lock()
	p.friendRequests["friendship:test"] = incomingFriendRequest{
		id: "friendship:test", contactID: "alice", ticket: "ticket", scene: 3,
		received: time.Now().Add(-2 * friendRequestTTL),
	}
	p.friendRequestByContact["alice"] = "friendship:test"
	p.friendMu.Unlock()
	if err := p.FriendshipAccept("friendship:test"); !errors.Is(err, ErrFriendRequestMissing) {
		t.Fatalf("expired accept = %v", err)
	}

	p, err = newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.friendMu.Lock()
	p.friendRequests["friendship:test"] = incomingFriendRequest{
		id: "friendship:test", contactID: "alice", ticket: "ticket", scene: 3, received: time.Now(),
	}
	p.friendRequestByContact["alice"] = "friendship:test"
	p.friendMu.Unlock()
	if err := p.FriendshipAccept("friendship:test"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no runtime = %v", err)
	}
}

func TestFriendRequestPruningAndCapacityEviction(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}

	p.friendMu.Lock()
	p.friendRequests["friendship:expired"] = incomingFriendRequest{
		id:        "friendship:expired",
		contactID: "expired_user",
		ticket:    "ticket-expired",
		scene:     3,
		received:  time.Now().Add(-2 * friendRequestTTL),
	}
	p.friendRequestByContact["expired_user"] = "friendship:expired"
	p.friendMu.Unlock()

	sendReq := func(i int) {
		user := fmt.Sprintf("user_%02d", i)
		text := fmt.Sprintf(`<msg fromusername="%s" encryptusername="%s@stranger" opcode="1" scene="3" ticket="ticket-%s" content="hi %s"/>`, user, user, user, user)
		p.handleSyncMessage(driver.SyncMessage{
			Peer:      user,
			SenderID:  syncString(user),
			Outgoing:  false,
			Type:      37,
			Text:      &text,
			CreatedAt: time.Unix(1700001000+int64(i), 0),
			DedupeKey: "server:" + user + ":37",
		})
	}

	// Send user_00 first and sleep briefly so its received timestamp is strictly oldest.
	sendReq(0)
	time.Sleep(2 * time.Millisecond)

	p.friendMu.Lock()
	if _, ok := p.friendRequests["friendship:expired"]; ok {
		p.friendMu.Unlock()
		t.Fatal("expected expired friend request to be pruned")
	}
	if _, ok := p.friendRequestByContact["expired_user"]; ok {
		p.friendMu.Unlock()
		t.Fatal("expected expired contact index to be pruned")
	}
	p.friendMu.Unlock()

	for i := 1; i <= maxFriendRequests; i++ {
		sendReq(i)
	}

	p.friendMu.Lock()
	gotLen := len(p.friendRequests)
	_, oldestPresent := p.friendRequestByContact["user_00"]
	_, secondPresent := p.friendRequestByContact["user_01"]
	_, newestPresent := p.friendRequestByContact[fmt.Sprintf("user_%02d", maxFriendRequests)]
	p.friendMu.Unlock()

	if gotLen != maxFriendRequests {
		t.Fatalf("len(friendRequests) = %d, want %d", gotLen, maxFriendRequests)
	}
	if oldestPresent {
		t.Fatal("expected oldest request user_00 to be evicted")
	}
	if !secondPresent || !newestPresent {
		t.Fatalf("expected user_01=%v and user_%02d=%v to remain", secondPresent, maxFriendRequests, newestPresent)
	}

	if err := p.FriendshipAccept("user_00"); !errors.Is(err, ErrFriendRequestMissing) {
		t.Fatalf("accept evicted user_00 = %v, want ErrFriendRequestMissing", err)
	}
	if err := p.FriendshipAccept("user_01"); err != nil {
		t.Fatalf("accept retained user_01 = %v", err)
	}
}
