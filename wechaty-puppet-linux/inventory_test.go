package puppetlinux

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	_interface "github.com/wechaty/go-wechaty/wechaty/interface"
	"github.com/wechaty/go-wechaty/wechaty/user"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	runtimestore "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/storage/runtime"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

type fakeInventorySession struct {
	*fakeRuntime

	invMu           sync.Mutex
	initPages       []driver.InitContactPage
	contacts        map[string]driver.SyncContact
	rosters         map[string]driver.RoomRoster
	details         map[string]driver.GroupDetail
	avatars         map[string]driver.AvatarData
	syncQueue       []driver.SyncBatch
	syncCalls       int
	syncGateCall    int
	syncGateCh      chan struct{}
	lookupCalls     int
	lookupRoomCalls int
}

var _ driver.InventorySession = (*fakeInventorySession)(nil)

func (f *fakeInventorySession) InitContacts(_ context.Context, contactSeq, _ uint32) (driver.InitContactPage, error) {
	f.invMu.Lock()
	defer f.invMu.Unlock()
	if int(contactSeq) >= len(f.initPages) {
		return driver.InitContactPage{ContactSequence: contactSeq}, nil
	}
	return f.initPages[contactSeq], nil
}

func (f *fakeInventorySession) LookupContacts(_ context.Context, usernames []string) ([]driver.SyncContact, error) {
	f.invMu.Lock()
	defer f.invMu.Unlock()
	f.lookupCalls++
	var out []driver.SyncContact
	for _, u := range usernames {
		if c, ok := f.contacts[u]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeInventorySession) LookupRoom(_ context.Context, roomID string, _ uint32) (driver.RoomRoster, error) {
	f.invMu.Lock()
	defer f.invMu.Unlock()
	f.lookupRoomCalls++
	roster, ok := f.rosters[roomID]
	if !ok {
		return driver.RoomRoster{}, errors.New("room missing")
	}
	return roster, nil
}

func (f *fakeInventorySession) GroupDetail(_ context.Context, roomID string) (driver.GroupDetail, error) {
	f.invMu.Lock()
	defer f.invMu.Unlock()
	detail, ok := f.details[roomID]
	if !ok {
		return driver.GroupDetail{}, errors.New("detail missing")
	}
	return detail, nil
}

func (f *fakeInventorySession) FetchAvatar(_ context.Context, username, _ string) (driver.AvatarData, error) {
	f.invMu.Lock()
	defer f.invMu.Unlock()
	av, ok := f.avatars[username]
	if !ok {
		return driver.AvatarData{}, errors.New("avatar missing")
	}
	return av, nil
}

func (f *fakeInventorySession) Sync(ctx context.Context, cursor driver.SyncCursor) (driver.SyncBatch, error) {
	f.invMu.Lock()
	f.syncCalls++
	callNum := f.syncCalls
	gateCall := f.syncGateCall
	gateCh := f.syncGateCh
	f.invMu.Unlock()

	if gateCall > 0 && callNum == gateCall && gateCh != nil {
		select {
		case <-gateCh:
		case <-ctx.Done():
			return driver.SyncBatch{}, ctx.Err()
		}
	}

	f.invMu.Lock()
	defer f.invMu.Unlock()
	if len(f.syncQueue) == 0 {
		return driver.SyncBatch{Cursor: cursor}, nil
	}
	batch := f.syncQueue[0]
	f.syncQueue = f.syncQueue[1:]
	if len(batch.Cursor) == 0 {
		batch.Cursor = cursor
	}
	return batch, nil
}

func TestOnlineInventoryHydrationPersistenceAndRoomEvents(t *testing.T) {
	mem := store.NewMemoryStore()
	rs, err := runtimestore.New(mem)
	if err != nil {
		t.Fatal(err)
	}
	avatarPNG := []byte("fake-avatar-png")
	session := &fakeInventorySession{
		fakeRuntime: newTestSession(),
		initPages: []driver.InitContactPage{
			{ContactSequence: 1, RoomSequence: 1, More: false, Usernames: []string{"alice", "room@chatroom"}},
		},
		contacts: map[string]driver.SyncContact{
			"alice": {
				Username:       "alice",
				Nickname:       "Alice",
				Remark:         "AliceRemark",
				Alias:          "alice_wx",
				SmallAvatarURL: "https://wx.qlogo.cn/alice",
				Sex:            2,
				BitMask:        0x41,
				BitVal:         0x41,
				Province:       "Guangdong",
				City:           "Shenzhen",
			},
			"room@chatroom": {
				Username:      "room@chatroom",
				Nickname:      "Initial Topic",
				ChatRoomOwner: "alice",
			},
		},
		rosters: map[string]driver.RoomRoster{
			"room@chatroom": {
				RoomID:  "room@chatroom",
				Version: 1,
				Owner:   "alice",
				Members: []driver.RoomMemberInfo{
					{Username: "alice", Nickname: "Alice", RoomDisplayName: "Leader Alice"},
					{Username: "wxid_synthetic", Nickname: "Bot"},
				},
				FullMemberIDs:    []string{"alice", "wxid_synthetic"},
				HasFullMemberIDs: true,
				AdminIDs:         []string{"alice"},
				HasAdminIDs:      true,
			},
		},
		details: map[string]driver.GroupDetail{
			"room@chatroom": {GroupID: "room@chatroom", Announcement: "Welcome everyone!"},
		},
		avatars: map[string]driver.AvatarData{
			"alice":         {Bytes: avatarPNG, MediaType: "image/png"},
			"room@chatroom": {Bytes: avatarPNG, MediaType: "image/png"},
		},
	}

	p, err := newWithDriver(Options{
		SyncInterval:      5 * time.Millisecond,
		HeartbeatInterval: time.Millisecond,
	}, driverConfig{account: session, runtimeStore: rs})
	if err != nil {
		t.Fatal(err)
	}
	w := testWechaty(t, p)

	heartbeats := make(chan string, 8)
	topicCh := make(chan string, 4)
	joinCh := make(chan []string, 4)
	leaveCh := make(chan []string, 4)
	errs := make(chan error, 8)
	w.OnHeartbeat(func(_ *wechaty.Context, data string) { heartbeats <- data })
	w.OnRoomTopic(func(_ *wechaty.Context, _ *user.Room, newTopic, _ string, _ _interface.IContact, _ time.Time) {
		topicCh <- newTopic
	})
	w.OnRoomJoin(func(_ *wechaty.Context, _ *user.Room, invitees []_interface.IContact, _ _interface.IContact, _ time.Time) {
		var ids []string
		for _, c := range invitees {
			ids = append(ids, c.ID())
		}
		joinCh <- ids
	})
	w.OnRoomLeave(func(_ *wechaty.Context, _ *user.Room, removees []_interface.IContact, _ _interface.IContact, _ time.Time) {
		var ids []string
		for _, c := range removees {
			ids = append(ids, c.ID())
		}
		leaveCh <- ids
	})
	w.OnError(func(_ *wechaty.Context, err error) { errs <- err })

	if err := w.Start(); err != nil {
		t.Fatal(err)
	}

	// Wait for bootstrap + first heartbeat.
	select {
	case <-heartbeats:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat timeout")
	}

	// Verify online lazy hydration for contact, room, members, announcement, avatars.
	cPayload, err := p.ContactPayload("alice")
	if err != nil || cPayload.Name != "Alice" || cPayload.Alias != "AliceRemark" ||
		cPayload.WeiXin != "alice_wx" || !cPayload.Friend || !cPayload.Star || cPayload.City != "Shenzhen" {
		t.Fatalf("contact payload = %+v, %v", cPayload, err)
	}
	rPayload, err := p.RoomPayload("room@chatroom")
	if err != nil || rPayload.Topic != "Initial Topic" || rPayload.OwnerId != "alice" || len(rPayload.MemberIdList) != 2 {
		t.Fatalf("room payload = %+v, %v", rPayload, err)
	}
	rmPayload, err := p.RoomMemberPayload("room@chatroom", "alice")
	if err != nil || rmPayload.RoomAlias != "Leader Alice" {
		t.Fatalf("room member = %+v, %v", rmPayload, err)
	}
	ann, err := p.RoomAnnounce("room@chatroom")
	if err != nil || ann != "Welcome everyone!" {
		t.Fatalf("room announce = %q, %v", ann, err)
	}
	avBox, err := p.ContactAvatar("alice")
	if err != nil {
		t.Fatalf("contact avatar: %v", err)
	}
	if avBytes, err := avBox.ToBytes(); err != nil || !bytes.Equal(avBytes, avatarPNG) {
		t.Fatalf("avatar bytes = %q, %v", avBytes, err)
	}

	// Simulate ModContact changing room topic and adding "bob", then removing "bob".
	session.invMu.Lock()
	session.rosters["room@chatroom"] = driver.RoomRoster{
		RoomID:           "room@chatroom",
		Version:          2,
		Owner:            "alice",
		FullMemberIDs:    []string{"alice", "bob", "wxid_synthetic"},
		HasFullMemberIDs: true,
	}
	session.syncQueue = append(session.syncQueue, driver.SyncBatch{
		Contacts: []driver.SyncContact{{
			Username:      "room@chatroom",
			Nickname:      "Renamed Topic",
			ChatRoomOwner: "alice",
		}},
	})
	session.invMu.Unlock()

	select {
	case err := <-errs:
		t.Fatalf("unexpected error on topic/join: %v", err)
	case topic := <-topicCh:
		if topic != "Renamed Topic" {
			t.Fatalf("new topic = %q", topic)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("room-topic timeout")
	}
	select {
	case joined := <-joinCh:
		if len(joined) != 1 || joined[0] != "bob" {
			t.Fatalf("joined = %v", joined)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("room-join timeout")
	}

	// Simulate DelContact removing self from the room.
	session.invMu.Lock()
	session.syncQueue = append(session.syncQueue, driver.SyncBatch{
		DeletedContacts: []string{"room@chatroom"},
	})
	session.invMu.Unlock()
	select {
	case left := <-leaveCh:
		if len(left) != 1 || left[0] != "wxid_synthetic" {
			t.Fatalf("left = %v", left)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("room-leave timeout")
	}
	p.Stop()

	// Restart a fresh Puppet with the same RuntimeStore and NO InventorySession
	// to verify persisted online contacts survive restart.
	p2, err := newWithDriver(Options{
		DisableSync: true,
	}, driverConfig{account: newTestSession(), runtimeStore: rs})
	if err != nil {
		t.Fatal(err)
	}
	if err := p2.Start(); err != nil {
		t.Fatal(err)
	}
	defer p2.Stop()
	reloaded, err := p2.ContactPayload("alice")
	if err != nil || reloaded.Name != "Alice" || reloaded.Alias != "AliceRemark" {
		t.Fatalf("reloaded contact = %+v, %v", reloaded, err)
	}
}

func TestWaitInitialSyncRecencyAndBatchHydration(t *testing.T) {
	statusXML := `<msg><op id="4"><name>ChatSession</name><username>filehelper,status_top@chatroom,status_second@chatroom</username></op></msg>`
	msgText := "hello recent group"
	sender := "wxid_star"
	msgID := "7001"
	session := &fakeInventorySession{
		fakeRuntime: newTestSession(),
		initPages: []driver.InitContactPage{
			{
				ContactSequence: 1,
				RoomSequence:    1,
				More:            false,
				Usernames: []string{
					"wxid_star",
					"wxid_regular",
					"wxid_missing",
					"stub_alpha@chatroom",
					"stub_beta@chatroom",
				},
			},
		},
		contacts: map[string]driver.SyncContact{
			"wxid_star": {
				Username: "wxid_star",
				Nickname: "Star Friend",
				Remark:   "VIP",
				BitMask:  0xffffffff,
				BitVal:   0x41, // Friend + Star
			},
			"wxid_regular": {
				Username: "wxid_regular",
				Nickname: "Regular Friend",
				BitMask:  0xffffffff,
				BitVal:   0x01, // Friend only, not starred
			},
			"msg_newest@chatroom": {
				Username: "msg_newest@chatroom",
				Nickname: "Newest Active Room",
			},
			"status_top@chatroom": {
				Username: "status_top@chatroom",
				Nickname: "StatusNotify Top Room",
			},
		},
		rosters: map[string]driver.RoomRoster{},
		syncQueue: []driver.SyncBatch{
			{
				Continuation: true,
				Contacts: []driver.SyncContact{
					{Username: "mod_room@chatroom", Nickname: "ModContact Room"},
				},
				Messages: []driver.SyncMessage{
					{
						Peer:      "wxid_synthetic",
						Type:      51,
						Text:      &statusXML,
						CreatedAt: time.Unix(1700000100, 0),
						DedupeKey: "status-1",
					},
				},
			},
			{
				Continuation: false,
				Messages: []driver.SyncMessage{
					{
						Peer:            "msg_newest@chatroom",
						SenderID:        &sender,
						ServerMessageID: &msgID,
						Type:            1,
						Text:            &msgText,
						CreatedAt:       time.Unix(1700000200, 0),
						DedupeKey:       "msg-1",
					},
				},
			},
		},
	}

	p, err := newWithDriver(Options{
		SyncInterval: time.Hour,
	}, driverConfig{account: session})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.WaitInitialSync(ctx); err != nil {
		t.Fatalf("WaitInitialSync: %v", err)
	}

	// Verify recent room ordering:
	// 1. msg_newest@chatroom (ts=1700000200)
	// 2. status_top@chatroom (ts=1700000100)
	// 3. status_second@chatroom (ts=1700000099)
	// 4. mod_room@chatroom (modSeq=1)
	// 5. stub_alpha@chatroom, stub_beta@chatroom (LastActiveAt=0, alphabetical)
	rooms, err := p.RoomList()
	if err != nil {
		t.Fatalf("RoomList: %v", err)
	}
	wantRooms := []string{
		"msg_newest@chatroom",
		"status_top@chatroom",
		"status_second@chatroom",
		"mod_room@chatroom",
		"stub_alpha@chatroom",
		"stub_beta@chatroom",
	}
	if len(rooms) != len(wantRooms) {
		t.Fatalf("rooms = %v, want %v", rooms, wantRooms)
	}
	for i := range wantRooms {
		if rooms[i] != wantRooms[i] {
			t.Fatalf("rooms[%d] = %q, want %q (all=%v)", i, rooms[i], wantRooms[i], rooms)
		}
	}

	// Batch hydrate contacts and verify Star bitmask accuracy + zero re-lookup.
	n, err := p.HydrateContacts(ctx, []string{"wxid_star", "wxid_regular", "wxid_missing"})
	if err != nil || n != 3 {
		t.Fatalf("HydrateContacts = %d, %v", n, err)
	}
	session.invMu.Lock()
	callsAfterFirst := session.lookupCalls
	session.invMu.Unlock()
	if callsAfterFirst != 1 {
		t.Fatalf("expected 1 batched LookupContacts call, got %d", callsAfterFirst)
	}

	starPayload, err := p.ContactPayload("wxid_star")
	if err != nil || !starPayload.Star || !starPayload.Friend || starPayload.Alias != "VIP" {
		t.Fatalf("star payload = %+v, %v", starPayload, err)
	}
	regPayload, err := p.ContactPayload("wxid_regular")
	if err != nil || regPayload.Star || !regPayload.Friend {
		t.Fatalf("regular payload = %+v, %v", regPayload, err)
	}

	// Second HydrateContacts + ContactPayload on missing slot must perform 0 new lookups.
	n2, err := p.HydrateContacts(ctx, []string{"wxid_star", "wxid_regular", "wxid_missing"})
	if err != nil || n2 != 0 {
		t.Fatalf("second HydrateContacts = %d, %v", n2, err)
	}
	if _, err := p.ContactPayload("wxid_missing"); err != nil {
		t.Fatalf("ContactPayload(wxid_missing): %v", err)
	}
	session.invMu.Lock()
	callsAfterSecond := session.lookupCalls
	session.invMu.Unlock()
	if callsAfterSecond != callsAfterFirst {
		t.Fatalf("expected no redundant lookups, got %d -> %d", callsAfterFirst, callsAfterSecond)
	}
}

func TestInitialSyncBoundedPagesSkipLazyLookupRoomAndHydrateRoomTopic(t *testing.T) {
	mem := store.NewMemoryStore()
	rs, err := runtimestore.New(mem)
	if err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	closedGate := false
	closeGate := func() {
		if !closedGate {
			close(gate)
			closedGate = true
		}
	}
	defer closeGate()

	queue := make([]driver.SyncBatch, 10)
	for i := range queue {
		queue[i] = driver.SyncBatch{
			Cursor:       driver.SyncCursor{'c', byte('0' + i)},
			Continuation: i < len(queue)-1,
		}
	}
	queue[0].Contacts = []driver.SyncContact{
		{Username: "uncached@chatroom", ChatRoomOwner: "alice"},
	}
	queue[9].Contacts = []driver.SyncContact{
		{Username: "page10@chatroom", Nickname: "Late Room"},
	}

	session := &fakeInventorySession{
		fakeRuntime: newTestSession(),
		initPages: []driver.InitContactPage{
			{ContactSequence: 1, RoomSequence: 1, More: false, Usernames: []string{"alice", "wxid_missing"}},
		},
		contacts: map[string]driver.SyncContact{
			"alice":             {Username: "alice", Nickname: "Alice"},
			"uncached@chatroom": {Username: "uncached@chatroom", Nickname: "Hydrated Topic", ChatRoomOwner: "alice"},
			"page10@chatroom":   {Username: "page10@chatroom", Nickname: "Late Room"},
		},
		rosters: map[string]driver.RoomRoster{
			"uncached@chatroom": {
				RoomID:           "uncached@chatroom",
				Version:          1,
				Owner:            "alice",
				Members:          []driver.RoomMemberInfo{{Username: "alice", Nickname: "Alice"}},
				FullMemberIDs:    []string{"alice"},
				HasFullMemberIDs: true,
			},
		},
		details: map[string]driver.GroupDetail{
			"uncached@chatroom": {GroupID: "uncached@chatroom"},
		},
		syncQueue:    queue,
		syncGateCall: 9,
		syncGateCh:   gate,
	}

	p, err := newWithDriver(Options{
		SyncInterval:      5 * time.Millisecond,
		HeartbeatInterval: time.Millisecond,
	}, driverConfig{account: session, runtimeStore: rs})
	if err != nil {
		t.Fatal(err)
	}
	w := testWechaty(t, p)

	joinCh := make(chan []string, 4)
	w.OnRoomJoin(func(_ *wechaty.Context, _ *user.Room, invitees []_interface.IContact, _ _interface.IContact, _ time.Time) {
		var ids []string
		for _, c := range invitees {
			ids = append(ids, c.ID())
		}
		joinCh <- ids
	})

	if err := w.Start(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. WaitInitialSync unblocks after the 8-page initial catch-up pass while page 9 is still blocked.
	if err := p.WaitInitialSync(ctx); err != nil {
		t.Fatalf("WaitInitialSync: %v", err)
	}
	session.invMu.Lock()
	syncCallsBeforeUnblock := session.syncCalls
	lookupRoomCallsInitial := session.lookupRoomCalls
	session.invMu.Unlock()
	if syncCallsBeforeUnblock < 8 {
		t.Fatalf("expected at least 8 sync calls during initial pass, got %d", syncCallsBeforeUnblock)
	}
	// 2. Uncached chatroom ModContact during NewSync must not trigger synchronous LookupRoom.
	if lookupRoomCallsInitial != 0 {
		t.Fatalf("expected 0 LookupRoom calls for uncached room during sync, got %d", lookupRoomCallsInitial)
	}

	// Unblock remaining catch-up pages and confirm page 10 drains asynchronously.
	closeGate()
	deadline := time.Now().Add(2 * time.Second)
	for {
		rooms, err := p.RoomList()
		if err != nil {
			t.Fatal(err)
		}
		foundLate := false
		for _, id := range rooms {
			if id == "page10@chatroom" {
				foundLate = true
				break
			}
		}
		if foundLate {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("late room page10@chatroom never drained; rooms=%v", rooms)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. Room with Owner != "" and Topic == "" must still be hydrated by HydrateContacts.
	session.invMu.Lock()
	lookupsBeforeRoomHydrate := session.lookupCalls
	session.invMu.Unlock()
	hydrated, err := p.HydrateContacts(ctx, []string{"uncached@chatroom"})
	if err != nil || hydrated != 1 {
		t.Fatalf("HydrateContacts(uncached@chatroom) = %d, %v", hydrated, err)
	}
	session.invMu.Lock()
	lookupsAfterRoomHydrate := session.lookupCalls
	session.invMu.Unlock()
	if lookupsAfterRoomHydrate != lookupsBeforeRoomHydrate+1 {
		t.Fatalf("expected room without Topic to be looked up once, got %d -> %d", lookupsBeforeRoomHydrate, lookupsAfterRoomHydrate)
	}

	// RoomPayload populates roster MemberIDs so subsequent ModContact emits room-join via LookupRoom.
	rp, err := p.RoomPayload("uncached@chatroom")
	if err != nil {
		t.Fatalf("RoomPayload(uncached@chatroom): %v", err)
	}
	if rp.Topic != "Hydrated Topic" || len(rp.MemberIdList) != 1 {
		t.Fatalf("unexpected room payload: %+v", rp)
	}
	session.invMu.Lock()
	if session.lookupRoomCalls != 1 {
		session.invMu.Unlock()
		t.Fatalf("expected 1 LookupRoom from RoomPayload, got %d", session.lookupRoomCalls)
	}
	session.rosters["uncached@chatroom"] = driver.RoomRoster{
		RoomID:  "uncached@chatroom",
		Version: 2,
		Owner:   "alice",
		Members: []driver.RoomMemberInfo{
			{Username: "alice", Nickname: "Alice"},
			{Username: "bob", Nickname: "Bob"},
		},
		FullMemberIDs:    []string{"alice", "bob"},
		HasFullMemberIDs: true,
	}
	session.syncQueue = append(session.syncQueue, driver.SyncBatch{
		Cursor:   driver.SyncCursor("c11"),
		Contacts: []driver.SyncContact{{Username: "uncached@chatroom", Nickname: "Hydrated Topic", ChatRoomOwner: "alice"}},
	})
	session.invMu.Unlock()

	select {
	case joined := <-joinCh:
		if len(joined) != 1 || joined[0] != "bob" {
			t.Fatalf("unexpected room-join invitees = %v", joined)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected room-join after cached room ModContact")
	}
	session.invMu.Lock()
	if session.lookupRoomCalls < 2 {
		session.invMu.Unlock()
		t.Fatalf("expected LookupRoom after cached room ModContact, got %d", session.lookupRoomCalls)
	}
	// 4. Empty LookupContacts result for wxid_missing marks it Hydrated so ContactPayload skips re-lookup.
	lookupsBeforeMissing := session.lookupCalls
	session.invMu.Unlock()
	if _, err := p.HydrateContacts(ctx, []string{"wxid_missing"}); err != nil {
		t.Fatalf("HydrateContacts(wxid_missing): %v", err)
	}
	session.invMu.Lock()
	lookupsAfterMissing := session.lookupCalls
	session.invMu.Unlock()
	if lookupsAfterMissing != lookupsBeforeMissing+1 {
		t.Fatalf("expected 1 lookup for wxid_missing, got %d -> %d", lookupsBeforeMissing, lookupsAfterMissing)
	}
	if _, err := p.ContactPayload("wxid_missing"); err != nil {
		t.Fatalf("ContactPayload(wxid_missing): %v", err)
	}
	session.invMu.Lock()
	lookupsAfterPayload := session.lookupCalls
	session.invMu.Unlock()
	if lookupsAfterPayload != lookupsAfterMissing {
		t.Fatalf("expected 0 redundant lookups after missing contact marked hydrated, got %d -> %d", lookupsAfterMissing, lookupsAfterPayload)
	}
}

func TestColdStartCatchupSkipsMessageReadyStormAndEmitsLiveMessages(t *testing.T) {
	mem := store.NewMemoryStore()
	rs, err := runtimestore.New(mem)
	if err != nil {
		t.Fatal(err)
	}

	histRoomText := "historical group msg"
	histDMText := "historical dm msg"
	senderAlice := "alice"
	senderBob := "bob"
	session := &fakeInventorySession{
		fakeRuntime: newTestSession(),
		initPages: []driver.InitContactPage{
			{ContactSequence: 1, RoomSequence: 1, More: false, Usernames: []string{"alice", "bob"}},
		},
		contacts: map[string]driver.SyncContact{
			"alice":          {Username: "alice", Nickname: "Alice"},
			"bob":            {Username: "bob", Nickname: "Bob"},
			"room1@chatroom": {Username: "room1@chatroom", Nickname: "Room One", ChatRoomOwner: "alice"},
		},
		rosters: map[string]driver.RoomRoster{
			"room1@chatroom": {
				RoomID:           "room1@chatroom",
				Version:          1,
				Owner:            "alice",
				Members:          []driver.RoomMemberInfo{{Username: "alice", Nickname: "Alice"}},
				FullMemberIDs:    []string{"alice"},
				HasFullMemberIDs: true,
			},
		},
		syncQueue: []driver.SyncBatch{
			{
				Cursor:       driver.SyncCursor("c1"),
				Continuation: false,
				Messages: []driver.SyncMessage{
					{
						Peer:            "room1@chatroom",
						SenderID:        &senderAlice,
						ServerMessageID: syncString("9001"),
						Type:            1,
						Text:            &histRoomText,
						CreatedAt:       time.Unix(1700000010, 0),
						DedupeKey:       "hist-room-1",
					},
					{
						Peer:            "bob",
						SenderID:        &senderBob,
						ServerMessageID: syncString("9002"),
						Type:            1,
						Text:            &histDMText,
						CreatedAt:       time.Unix(1700000020, 0),
						DedupeKey:       "hist-dm-2",
					},
				},
			},
		},
	}

	p, err := newWithDriver(Options{
		SyncInterval:      5 * time.Millisecond,
		HeartbeatInterval: time.Millisecond,
	}, driverConfig{account: session, runtimeStore: rs})
	if err != nil {
		t.Fatal(err)
	}
	w := testWechaty(t, p)

	msgs := make(chan string, 8)
	w.OnMessage(func(_ *wechaty.Context, msg *user.Message) {
		msgs <- msg.Text()
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.WaitInitialSync(ctx); err != nil {
		t.Fatalf("WaitInitialSync: %v", err)
	}

	// Cold-start catch-up must not replay old messages through go-wechaty Message.Ready()
	// (only go-wechaty's initial OnLogin LoadSelf lookup may occur).
	session.invMu.Lock()
	lookupsAfterCatchup := session.lookupCalls
	roomLookupsAfterCatchup := session.lookupRoomCalls
	session.invMu.Unlock()
	if lookupsAfterCatchup > 1 || roomLookupsAfterCatchup != 0 {
		t.Fatalf("expected at most 1 self lookup and 0 room lookups during cold-start catchup, got contacts=%d rooms=%d", lookupsAfterCatchup, roomLookupsAfterCatchup)
	}
	if alice, ok := p.inventory.contact("alice"); !ok || alice.Hydrated {
		t.Fatalf("expected alice to remain unhydrated after cold-start catchup, got ok=%v contact=%+v", ok, alice)
	}
	if bob, ok := p.inventory.contact("bob"); !ok || bob.Hydrated {
		t.Fatalf("expected bob to remain unhydrated after cold-start catchup, got ok=%v contact=%+v", ok, bob)
	}
	select {
	case unexpected := <-msgs:
		t.Fatalf("expected no OnMessage replay for cold-start backlog, got %q", unexpected)
	case <-time.After(40 * time.Millisecond):
	}

	// Historical message still updated room recency in RoomList.
	rooms, err := p.RoomList()
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0] != "room1@chatroom" {
		t.Fatalf("expected room1@chatroom in RoomList from cold-start message activity, got %v", rooms)
	}

	// Live message after catch-up completes MUST emit OnMessage normally.
	liveText := "live ping"
	session.invMu.Lock()
	session.syncQueue = append(session.syncQueue, driver.SyncBatch{
		Cursor: driver.SyncCursor("c2"),
		Messages: []driver.SyncMessage{
			{
				Peer:            "room1@chatroom",
				SenderID:        &senderAlice,
				ServerMessageID: syncString("9003"),
				Type:            1,
				Text:            &liveText,
				CreatedAt:       time.Unix(1700000100, 0),
				DedupeKey:       "live-room-3",
			},
		},
	})
	session.invMu.Unlock()

	select {
	case got := <-msgs:
		if got != liveText {
			t.Fatalf("got live OnMessage %q, want %q", got, liveText)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live OnMessage after initial catch-up")
	}
}

func TestSyncDeletedContactsRemovesContactAndEmitsRoomLeave(t *testing.T) {
	kv := store.NewMemoryStore()
	rtStore, err := runtimestore.New(kv)
	if err != nil {
		t.Fatal(err)
	}
	session := &fakeInventorySession{
		fakeRuntime: newTestSession(),
		initPages: []driver.InitContactPage{
			{ContactSequence: 1, RoomSequence: 1, More: false, Usernames: []string{"alice", "bob", "room_del@chatroom", "room_keep@chatroom"}},
		},
		contacts: map[string]driver.SyncContact{
			"alice":              {Username: "alice", Nickname: "Alice"},
			"bob":                {Username: "bob", Nickname: "Bob"},
			"room_del@chatroom":  {Username: "room_del@chatroom", Nickname: "Temp Room", ChatRoomOwner: "alice"},
			"room_keep@chatroom": {Username: "room_keep@chatroom", Nickname: "Kept Room", ChatRoomOwner: "alice"},
		},
		rosters: map[string]driver.RoomRoster{
			"room_del@chatroom": {
				RoomID:           "room_del@chatroom",
				Version:          1,
				Owner:            "alice",
				Members:          []driver.RoomMemberInfo{{Username: "alice", Nickname: "Alice"}, {Username: "wxid_synthetic", Nickname: "Bot"}},
				FullMemberIDs:    []string{"alice", "wxid_synthetic"},
				HasFullMemberIDs: true,
			},
			"room_keep@chatroom": {
				RoomID:           "room_keep@chatroom",
				Version:          1,
				Owner:            "alice",
				Members:          []driver.RoomMemberInfo{{Username: "alice", Nickname: "Alice"}, {Username: "wxid_synthetic", Nickname: "Bot"}},
				FullMemberIDs:    []string{"alice", "wxid_synthetic"},
				HasFullMemberIDs: true,
			},
		},
	}

	p, err := newWithDriver(Options{
		SyncInterval:      5 * time.Millisecond,
		HeartbeatInterval: time.Millisecond,
	}, driverConfig{account: session, runtimeStore: rtStore})
	if err != nil {
		t.Fatal(err)
	}

	leaveCh := make(chan *schemas.EventRoomLeavePayload, 2)
	msgCh := make(chan string, 4)
	p.On(schemas.PuppetEventNameRoomLeave, func(args ...interface{}) {
		leaveCh <- args[0].(*schemas.EventRoomLeavePayload)
	})
	p.On(schemas.PuppetEventNameMessage, func(args ...interface{}) {
		msgCh <- args[0].(*schemas.EventMessagePayload).MessageId
	})

	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.WaitInitialSync(ctx); err != nil {
		t.Fatalf("WaitInitialSync: %v", err)
	}

	session.invMu.Lock()
	session.syncQueue = append(session.syncQueue, driver.SyncBatch{
		Cursor:          driver.SyncCursor("c2"),
		DeletedContacts: []string{"bob", "room_del@chatroom"},
		Messages: []driver.SyncMessage{
			{
				Peer:            "alice",
				SenderID:        syncString("alice"),
				ServerMessageID: syncString("9501"),
				Type:            1,
				Text:            syncString("after-delete"),
				CreatedAt:       time.Unix(1700000200, 0),
				DedupeKey:       "after-del-1",
			},
		},
	})
	session.invMu.Unlock()

	var leavePayload *schemas.EventRoomLeavePayload
	select {
	case leavePayload = <-leaveCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for room-leave event on DeletedContacts")
	}
	select {
	case <-msgCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sentinel message after persistRuntimeState")
	}

	if leavePayload.RoomId != "room_del@chatroom" {
		t.Fatalf("RoomLeave RoomId = %q, want room_del@chatroom", leavePayload.RoomId)
	}
	var sawSelf bool
	for _, id := range leavePayload.RemoveeIdList {
		if id == "wxid_synthetic" {
			sawSelf = true
			break
		}
	}
	if !sawSelf {
		t.Fatalf("RoomLeave RemoveeIdList = %v, want wxid_synthetic", leavePayload.RemoveeIdList)
	}

	if _, ok := p.inventory.contact("bob"); ok {
		t.Fatal("expected bob removed from p.inventory")
	}
	contacts, err := p.ContactList()
	if err != nil {
		t.Fatalf("ContactList: %v", err)
	}
	for _, id := range contacts {
		if id == "bob" {
			t.Fatalf("expected bob removed from ContactList(), got %v", contacts)
		}
	}
	rooms, err := p.RoomList()
	if err != nil {
		t.Fatalf("RoomList: %v", err)
	}
	var sawKeepRoom bool
	for _, id := range rooms {
		if id == "room_del@chatroom" {
			t.Fatalf("expected room_del@chatroom removed from RoomList(), got %v", rooms)
		}
		if id == "room_keep@chatroom" {
			sawKeepRoom = true
		}
	}
	if !sawKeepRoom {
		t.Fatalf("expected room_keep@chatroom to remain in RoomList(), got %v", rooms)
	}

	snap, err := rtStore.LoadRuntimeState(context.Background(), "wxid_synthetic")
	if err != nil {
		t.Fatalf("LoadRuntimeState: %v", err)
	}
	if snap == nil {
		t.Fatal("LoadRuntimeState returned nil snapshot")
	}
	if _, ok := snap.Contacts["bob"]; ok {
		t.Fatalf("expected bob deleted from persisted RuntimeState, got %+v", snap.Contacts)
	}
	if _, ok := snap.Rooms["room_del@chatroom"]; ok {
		t.Fatalf("expected room_del@chatroom deleted from persisted RuntimeState, got %+v", snap.Rooms)
	}
}
