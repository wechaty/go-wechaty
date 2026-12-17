package puppetlinux

import (
	"errors"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func TestSetContactAlias(t *testing.T) {
	runtime := &fakeRuntime{contactResult: driver.ContactMutationReceipt{Accepted: true}}
	p := roomMutationPuppet(t, runtime)
	if err := p.SetContactAlias("alice", "New alias"); err != nil {
		t.Fatal(err)
	}
	if runtime.contactCalls != 1 || runtime.contactID != "alice" || runtime.contactAlias != "New alias" {
		t.Fatalf("call = %+v", runtime)
	}
}

func TestSetContactAliasOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		result driver.ContactMutationReceipt
		err    error
		want   error
	}{
		{"uncertain", driver.ContactMutationReceipt{Uncertain: true}, nil, ErrContactMutationUncertain},
		{"unavailable", driver.ContactMutationReceipt{}, driver.ErrContactUnavailable, driver.ErrContactUnavailable},
		{"stopped", driver.ContactMutationReceipt{}, driver.ErrSessionStopped, driver.ErrSessionStopped},
		{"transport", driver.ContactMutationReceipt{}, errors.New("transport"), ErrContactMutationUncertain},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{contactResult: c.result, contactErr: c.err}
			p := roomMutationPuppet(t, runtime)
			if err := p.SetContactAlias("alice", "Alias"); !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if runtime.contactCalls != 1 {
				t.Fatalf("calls = %d", runtime.contactCalls)
			}
		})
	}

	runtime := &fakeRuntime{contactResult: driver.ContactMutationReceipt{ServiceCode: 7}}
	p := roomMutationPuppet(t, runtime)
	err := p.SetContactAlias("alice", "Alias")
	var rejected *driver.ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 {
		t.Fatalf("rejection = %v", err)
	}
}

func TestSetContactAliasRejectsInvalidInput(t *testing.T) {
	runtime := &fakeRuntime{}
	p := roomMutationPuppet(t, runtime)
	for _, c := range []struct {
		id, alias string
	}{
		{"", "alias"},
		{"room@chatroom", "alias"},
		{"bad id", "alias"},
		{"alice", " padded"},
		{"alice", "line\nbreak"},
		{"alice", strings.Repeat("a", maxContactAliasBytes+1)},
	} {
		if err := p.SetContactAlias(c.id, c.alias); err == nil {
			t.Fatalf("input %q/%q accepted", c.id, c.alias)
		}
	}
	if runtime.contactCalls != 0 {
		t.Fatal("invalid alias reached the runtime")
	}
}

func TestSetContactAliasWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetContactAlias("alice", "Alias"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
}
