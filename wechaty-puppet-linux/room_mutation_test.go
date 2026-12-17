package puppetlinux

import (
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func roomMutationPuppet(t *testing.T, runtime *fakeRuntime) *PuppetLinux {
	t.Helper()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	return p
}

func TestRoomMutations(t *testing.T) {
	runtime := &fakeRuntime{roomResult: driver.RoomMutationReceipt{
		Accepted: true,
		RoomID:   "new@chatroom",
	}}
	p := roomMutationPuppet(t, runtime)
	roomID, err := p.RoomCreate([]string{"alice", "bob"}, "New room")
	if err != nil || roomID != "new@chatroom" {
		t.Fatalf("create = %q, %v", roomID, err)
	}
	if runtime.roomAction != "create" || runtime.roomTopic != "New room" ||
		len(runtime.roomMembers) != 2 || runtime.roomMembers[0] != "alice" {
		t.Fatalf("create call = %+v", runtime)
	}

	runtime.roomResult = driver.RoomMutationReceipt{Accepted: true}
	if err := p.RoomAdd("room@chatroom", "alice"); err != nil {
		t.Fatal(err)
	}
	if runtime.roomAction != "add" || runtime.roomID != "room@chatroom" ||
		len(runtime.roomMembers) != 1 || runtime.roomMembers[0] != "alice" {
		t.Fatalf("add call = %+v", runtime)
	}
	if err := p.RoomDel("room@chatroom", "bob"); err != nil {
		t.Fatal(err)
	}
	if runtime.roomAction != "remove" || runtime.roomID != "room@chatroom" ||
		len(runtime.roomMembers) != 1 || runtime.roomMembers[0] != "bob" {
		t.Fatalf("remove call = %+v", runtime)
	}
	if err := p.SetRoomTopic("room@chatroom", "Renamed"); err != nil {
		t.Fatal(err)
	}
	if runtime.roomAction != "rename" || runtime.roomID != "room@chatroom" ||
		runtime.roomName != "Renamed" {
		t.Fatalf("rename call = %+v", runtime)
	}
	if err := p.RoomQuit("room@chatroom"); err != nil {
		t.Fatal(err)
	}
	if runtime.roomAction != "leave" || runtime.roomID != "room@chatroom" {
		t.Fatalf("leave call = %+v", runtime)
	}
	if err := p.SetRoomAnnounce("room@chatroom", ""); err != nil {
		t.Fatal(err)
	}
	if runtime.clearCalls != 1 || runtime.roomID != "room@chatroom" {
		t.Fatalf("clear call = %+v", runtime)
	}
	if err := p.SetRoomAnnounce("room@chatroom", "New announcement"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("non-empty announcement = %v", err)
	}
	if runtime.clearCalls != 1 {
		t.Fatal("non-empty announcement reached the runtime")
	}
	if runtime.roomCalls != 5 {
		t.Fatalf("room calls = %d", runtime.roomCalls)
	}
}

func TestRoomMutationOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		result  driver.RoomMutationReceipt
		err     error
		service string
		want    error
	}{
		{"uncertain", driver.RoomMutationReceipt{Uncertain: true}, nil, "", ErrRoomMutationUncertain},
		{"rejected", driver.RoomMutationReceipt{Accepted: false, ServiceCode: 7}, nil, "addchatroommember", nil},
		{"transport", driver.RoomMutationReceipt{}, errors.New("transport"), "", ErrRoomMutationUncertain},
		{"stopped", driver.RoomMutationReceipt{}, driver.ErrSessionStopped, "", driver.ErrSessionStopped},
		{"service rejection", driver.RoomMutationReceipt{}, &driver.ServiceRejected{Service: "addchatroommember", Code: 5}, "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{roomResult: c.result, roomErr: c.err}
			p := roomMutationPuppet(t, runtime)
			err := p.RoomAdd("room@chatroom", "alice")
			if c.want != nil {
				if !errors.Is(err, c.want) {
					t.Fatalf("error = %v, want %v", err, c.want)
				}
			} else if c.service != "" {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Service != c.service {
					t.Fatalf("rejection = %v", err)
				}
			} else {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != 5 {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.roomCalls != 1 {
				t.Fatalf("room calls = %d", runtime.roomCalls)
			}
		})
	}
}

func TestRoomCreateRequiresID(t *testing.T) {
	runtime := &fakeRuntime{roomResult: driver.RoomMutationReceipt{Accepted: true}}
	p := roomMutationPuppet(t, runtime)
	if _, err := p.RoomCreate([]string{"alice", "bob"}, "Room"); !errors.Is(err, ErrRoomMutationUncertain) {
		t.Fatalf("error = %v", err)
	}
}

func TestRoomMutationWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.RoomCreate([]string{"alice", "bob"}, "Room"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("create error = %v", err)
	}
	if err := p.RoomAdd("room@chatroom", "alice"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("add error = %v", err)
	}
	if err := p.RoomDel("room@chatroom", "alice"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("remove error = %v", err)
	}
	if err := p.SetRoomTopic("room@chatroom", "topic"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("rename error = %v", err)
	}
	if err := p.RoomQuit("room@chatroom"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("quit error = %v", err)
	}
	if err := p.SetRoomAnnounce("room@chatroom", ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("announce error = %v", err)
	}
}
