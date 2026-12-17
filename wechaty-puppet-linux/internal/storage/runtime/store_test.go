package runtime

import (
	"context"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

func TestRuntimeStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemoryStore()
	rs, err := New(mem)
	if err != nil {
		t.Fatal(err)
	}
	got, err := rs.LoadRuntimeState(ctx, "wxid_self")
	if err != nil || got != nil {
		t.Fatalf("empty load = %+v, %v", got, err)
	}
	want := &driver.RuntimeState{
		ContactSequence: 12,
		RoomSequence:    34,
		Contacts: map[string]driver.RuntimeContact{
			"alice": {Username: "alice", Nickname: "Alice", Remark: "Bestie", Alias: "alice_wx", Friend: true},
		},
		Rooms: map[string]driver.RuntimeRoom{
			"room@chatroom": {
				ID:           "room@chatroom",
				Topic:        "Team",
				Owner:        "alice",
				MemberIDs:    []string{"alice", "wxid_self"},
				Announcement: "Rules",
			},
		},
	}
	if err := rs.SaveRuntimeState(ctx, "wxid_self", want); err != nil {
		t.Fatal(err)
	}
	loaded, err := rs.LoadRuntimeState(ctx, "wxid_self")
	if err != nil || loaded == nil {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
	if loaded.ContactSequence != 12 || loaded.RoomSequence != 34 ||
		loaded.Contacts["alice"].Nickname != "Alice" ||
		loaded.Rooms["room@chatroom"].Topic != "Team" ||
		loaded.Rooms["room@chatroom"].Announcement != "Rules" {
		t.Fatalf("roundtrip mismatch: %+v", loaded)
	}
}
