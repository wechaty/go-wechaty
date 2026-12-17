package puppetlinux

import (
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func overlayPuppet(t *testing.T, runtime *fakeRuntime, profile model.ProfileReader) *PuppetLinux {
	t.Helper()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime, profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	return p
}

func TestRoomMutationOverlay(t *testing.T) {
	profile := newFakeProfile()
	runtime := &fakeRuntime{roomResult: driver.RoomMutationReceipt{Accepted: true}}
	p := overlayPuppet(t, runtime, profile)
	roomID := "room@chatroom"

	if err := p.SetRoomTopic(roomID, "New Topic"); err != nil {
		t.Fatal(err)
	}
	if topic, err := p.RoomTopic(roomID); err != nil || topic != "New Topic" {
		t.Fatalf("topic = %q, %v", topic, err)
	}
	payload, err := p.RoomRawPayload(roomID)
	if err != nil || payload.Topic != "New Topic" {
		t.Fatalf("payload = %+v, %v", payload, err)
	}
	if err := p.SetRoomAnnounce(roomID, ""); err != nil {
		t.Fatal(err)
	}
	if announce, err := p.RoomAnnounce(roomID); err != nil || announce != "" {
		t.Fatalf("announcement = %q, %v", announce, err)
	}
	if err := p.RoomAdd(roomID, "bob"); err != nil {
		t.Fatal(err)
	}
	members, err := p.RoomMemberList(roomID)
	if err != nil || len(members) != 3 || members[2] != "bob" {
		t.Fatalf("members after add = %v, %v", members, err)
	}
	bob, err := p.RoomMemberRawPayload(roomID, "bob")
	if err != nil || bob.Name != "bob" || bob.RoomAlias != "" {
		t.Fatalf("bob = %+v, %v", bob, err)
	}
	if err := p.RoomDel(roomID, "alice"); err != nil {
		t.Fatal(err)
	}
	members, err = p.RoomMemberList(roomID)
	if err != nil || len(members) != 2 || members[0] == "alice" {
		t.Fatalf("members after delete = %v, %v", members, err)
	}
	if _, err := p.RoomMemberRawPayload(roomID, "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted member = %v", err)
	}
	if err := p.RoomQuit(roomID); err != nil {
		t.Fatal(err)
	}
	rooms, err := p.RoomList()
	if err != nil || len(rooms) != 0 {
		t.Fatalf("rooms after quit = %v, %v", rooms, err)
	}
	if _, err := p.RoomRawPayload(roomID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("room after quit = %v", err)
	}
	if _, err := p.RoomMemberList(roomID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("members after quit = %v", err)
	}
}

func TestRoomCreateOverlay(t *testing.T) {
	profile := newFakeProfile()
	runtime := &fakeRuntime{roomResult: driver.RoomMutationReceipt{
		Accepted: true, RoomID: "new@chatroom",
	}}
	p := overlayPuppet(t, runtime, profile)
	roomID, err := p.RoomCreate([]string{"alice", "bob"}, "New Room")
	if err != nil || roomID != "new@chatroom" {
		t.Fatalf("create = %q, %v", roomID, err)
	}
	rooms, err := p.RoomList()
	if err != nil || len(rooms) != 2 || rooms[1] != "new@chatroom" {
		t.Fatalf("rooms = %v, %v", rooms, err)
	}
	payload, err := p.RoomRawPayload(roomID)
	if err != nil || payload.Topic != "New Room" || len(payload.MemberIdList) != 3 ||
		payload.OwnerId != "wxid_synthetic" {
		t.Fatalf("payload = %+v, %v", payload, err)
	}
	if topic, err := p.RoomTopic(roomID); err != nil || topic != "New Room" {
		t.Fatalf("topic = %q, %v", topic, err)
	}
	if announce, err := p.RoomAnnounce(roomID); err != nil || announce != "" {
		t.Fatalf("announcement = %q, %v", announce, err)
	}
}

func TestRoomCreateOverlayWithoutProfile(t *testing.T) {
	runtime := &fakeRuntime{roomResult: driver.RoomMutationReceipt{
		Accepted: true, RoomID: "new@chatroom",
	}}
	p := overlayPuppet(t, runtime, nil)
	roomID, err := p.RoomCreate([]string{"alice", "bob"}, "New Room")
	if err != nil {
		t.Fatal(err)
	}
	rooms, err := p.RoomList()
	if err != nil || len(rooms) != 1 || rooms[0] != roomID {
		t.Fatalf("rooms = %v, %v", rooms, err)
	}
	payload, err := p.RoomRawPayload(roomID)
	if err != nil || payload.Topic != "New Room" || len(payload.MemberIdList) != 3 {
		t.Fatalf("payload = %+v, %v", payload, err)
	}
}

func TestContactAliasOverlay(t *testing.T) {
	profile := newFakeProfile()
	runtime := &fakeRuntime{contactResult: driver.ContactMutationReceipt{Accepted: true}}
	p := overlayPuppet(t, runtime, profile)
	if err := p.SetContactAlias("alice", "New Alias"); err != nil {
		t.Fatal(err)
	}
	if alias, err := p.ContactAlias("alice"); err != nil || alias != "New Alias" {
		t.Fatalf("alias = %q, %v", alias, err)
	}
	payload, err := p.ContactRawPayload("alice")
	if err != nil || payload.Alias != "New Alias" {
		t.Fatalf("payload = %+v, %v", payload, err)
	}
	if err := p.SetContactAlias("alice", ""); err != nil {
		t.Fatal(err)
	}
	if alias, err := p.ContactAlias("alice"); err != nil || alias != "" {
		t.Fatalf("cleared alias = %q, %v", alias, err)
	}
	if err := p.SetContactAlias("bob", "Cached"); err != nil {
		t.Fatal(err)
	}
	if alias, err := p.ContactAlias("bob"); err != nil || alias != "Cached" {
		t.Fatalf("uncached alias = %q, %v", alias, err)
	}
	payload, err = p.ContactRawPayload("bob")
	if err != nil || payload.Alias != "Cached" {
		t.Fatalf("uncached payload = %+v, %v", payload, err)
	}
}

func TestOverlayClearsOnStop(t *testing.T) {
	profile := newFakeProfile()
	runtime := &fakeRuntime{
		roomResult:    driver.RoomMutationReceipt{Accepted: true},
		contactResult: driver.ContactMutationReceipt{Accepted: true},
	}
	p := overlayPuppet(t, runtime, profile)
	if err := p.SetRoomTopic("room@chatroom", "Changed"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetContactAlias("alice", "Changed"); err != nil {
		t.Fatal(err)
	}
	p.Stop()
	if topic, err := p.RoomTopic("room@chatroom"); err != nil || topic != "Room Topic" {
		t.Fatalf("topic after stop = %q, %v", topic, err)
	}
	if alias, err := p.ContactAlias("alice"); err != nil || alias != "Alice Remark" {
		t.Fatalf("alias after stop = %q, %v", alias, err)
	}
}
