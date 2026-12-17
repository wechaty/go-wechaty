package puppetlinux

import (
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func TestFriendshipSearchAndAdd(t *testing.T) {
	runtime := &fakeRuntime{friendResult: driver.FriendSearchResult{Username: "alice"}}
	p := roomMutationPuppet(t, runtime)
	username, err := p.FriendshipSearchWeixin("alice_wx")
	if err != nil || username != "alice" {
		t.Fatalf("search = %q, %v", username, err)
	}
	if runtime.friendCalls != 1 || runtime.searchQuery != "alice_wx" {
		t.Fatalf("search call = %+v", runtime)
	}
	if err := p.FriendshipAdd("alice", "hello"); err != nil {
		t.Fatal(err)
	}
	if runtime.addCalls != 1 || runtime.addUsername != "alice" || runtime.addMessage != "hello" {
		t.Fatalf("add call = %+v", runtime)
	}
}

func TestFriendshipSearchError(t *testing.T) {
	runtime := &fakeRuntime{friendErr: errors.New("transport")}
	p := roomMutationPuppet(t, runtime)
	if _, err := p.FriendshipSearchWeixin("alice_wx"); err == nil {
		t.Fatal("search error accepted")
	}
}

func TestFriendshipAddOutcomes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"search required", driver.ErrFriendSearchRequired, driver.ErrFriendSearchRequired},
		{"session stopped", driver.ErrSessionStopped, driver.ErrSessionStopped},
		{"transport", errors.New("transport"), ErrFriendRequestUncertain},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{friendErr: c.err}
			p := roomMutationPuppet(t, runtime)
			if err := p.FriendshipAdd("alice", "hello"); !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if runtime.addCalls != 1 {
				t.Fatalf("add calls = %d", runtime.addCalls)
			}
		})
	}

	runtime := &fakeRuntime{friendErr: &driver.ServiceRejected{Service: "contact", Code: 5}}
	p := roomMutationPuppet(t, runtime)
	err := p.FriendshipAdd("alice", "hello")
	var rejected *driver.ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 5 {
		t.Fatalf("service rejection = %v", err)
	}
}

func TestFriendshipWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.FriendshipSearchWeixin("alice_wx"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("search error = %v", err)
	}
	if err := p.FriendshipAdd("alice", "hello"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("add error = %v", err)
	}
}
