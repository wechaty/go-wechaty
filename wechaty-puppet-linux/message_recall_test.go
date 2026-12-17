package puppetlinux

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func recallTestMessage() model.Message {
	sender := "wxid_synthetic"
	peer := "alice"
	outgoing := true
	serverID := "18446744073709551615"
	return model.Message{
		ID: model.MessageID{
			Database: "message/message_0.db",
			Table:    "Msg_00000000000000000000000000000001",
			LocalID:  "123",
		},
		ServerID:   &serverID,
		Peer:       &peer,
		Sender:     &sender,
		Outgoing:   &outgoing,
		Type:       1,
		LocalType:  "1",
		CreateTime: 1700000000,
	}
}

func recallTestPuppet(t *testing.T, runtime *fakeRuntime) (*PuppetLinux, model.Message) {
	t.Helper()
	message := recallTestMessage()
	profile := newFakeProfile()
	profile.message = message
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime, profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	return p, message
}

func TestMessageRecall(t *testing.T) {
	runtime := &fakeRuntime{recallResult: driver.RecallReceipt{Accepted: true}}
	p, message := recallTestPuppet(t, runtime)
	ok, err := p.MessageRecall(message.ID.String())
	if err != nil || !ok {
		t.Fatalf("recall = %t, %v", ok, err)
	}
	want := driver.RecallRequest{
		PeerUsername:    "alice",
		ServerMessageID: "18446744073709551615",
		LocalID:         123,
		CreateTime:      1700000000,
	}
	if runtime.recallCalls != 1 || runtime.recallRequest != want {
		t.Fatalf("request = %+v, calls = %d", runtime.recallRequest, runtime.recallCalls)
	}
}

func TestMessageRecallRejectionAndErrors(t *testing.T) {
	cases := []struct {
		name    string
		result  driver.RecallReceipt
		err     error
		wantOK  bool
		wantErr error
	}{
		{"rejected", driver.RecallReceipt{Accepted: false, ServiceCode: 7}, nil, false, nil},
		{"transport", driver.RecallReceipt{}, errors.New("transport"), false, ErrRecallUncertain},
		{"stopped", driver.RecallReceipt{}, driver.ErrSessionStopped, false, driver.ErrSessionStopped},
		{"service rejection", driver.RecallReceipt{}, &driver.ServiceRejected{Service: "revoke", Code: 5}, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{recallResult: c.result, recallErr: c.err}
			p, message := recallTestPuppet(t, runtime)
			ok, err := p.MessageRecall(message.ID.String())
			if ok != c.wantOK {
				t.Fatalf("ok = %t", ok)
			}
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("error = %v, want %v", err, c.wantErr)
				}
			} else if c.name == "rejected" {
				if err != nil {
					t.Fatalf("rejection error = %v", err)
				}
			} else {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != 5 {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.recallCalls != 1 {
				t.Fatalf("recall calls = %d", runtime.recallCalls)
			}
		})
	}
}

func TestMessageRecallWithoutRuntime(t *testing.T) {
	message := recallTestMessage()
	profile := newFakeProfile()
	profile.message = message
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MessageRecall(message.ID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
}

func TestMessageRecallRejectsIneligibleTargets(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*model.Message)
	}{
		{"not outgoing", func(message *model.Message) { outgoing := false; message.Outgoing = &outgoing }},
		{"different sender", func(message *model.Message) { sender := "alice"; message.Sender = &sender }},
		{"missing outgoing flag", func(message *model.Message) { message.Outgoing = nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			message := recallTestMessage()
			c.mutate(&message)
			profile := newFakeProfile()
			profile.message = message
			runtime := &fakeRuntime{}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime, profile: profile})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			if _, err := p.MessageRecall(message.ID.String()); !errors.Is(err, ErrInvalidRecall) {
				t.Fatalf("error = %v", err)
			}
			if runtime.recallCalls != 0 {
				t.Fatal("ineligible recall was submitted")
			}
		})
	}

	message := recallTestMessage()
	message.ID.Database = "outbox"
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	p.store.put(message, "")
	if _, err := p.MessageRecall(message.ID.String()); !errors.Is(err, ErrInvalidRecall) {
		t.Fatalf("synthetic ID error = %v", err)
	}
	if runtime.recallCalls != 0 {
		t.Fatal("synthetic recall was submitted")
	}
}

func TestRecallRequestForMessage(t *testing.T) {
	valid := recallTestMessage()
	request, err := recallRequestForMessage(valid)
	if err != nil {
		t.Fatal(err)
	}
	if request.PeerUsername != "alice" || request.ServerMessageID != "18446744073709551615" ||
		request.LocalID != 123 || request.CreateTime != 1700000000 {
		t.Fatalf("request = %+v", request)
	}

	cases := []struct {
		name   string
		mutate func(*model.Message)
	}{
		{"zero type", func(message *model.Message) { message.Type = 0 }},
		{"control type", func(message *model.Message) { message.Type = 10000 }},
		{"sync ID", func(message *model.Message) { message.ID.Database = "sync" }},
		{"missing peer", func(message *model.Message) { message.Peer = nil }},
		{"empty peer", func(message *model.Message) { peer := ""; message.Peer = &peer }},
		{"space in peer", func(message *model.Message) { peer := "bad peer"; message.Peer = &peer }},
		{"control in peer", func(message *model.Message) { peer := "bad\npeer"; message.Peer = &peer }},
		{"long peer", func(message *model.Message) { peer := strings.Repeat("a", maxRecallPeerBytes+1); message.Peer = &peer }},
		{"missing server ID", func(message *model.Message) { message.ServerID = nil }},
		{"zero server ID", func(message *model.Message) { server := "0"; message.ServerID = &server }},
		{"leading zero server ID", func(message *model.Message) { server := "01"; message.ServerID = &server }},
		{"overflow server ID", func(message *model.Message) { server := "18446744073709551616"; message.ServerID = &server }},
		{"zero local ID", func(message *model.Message) { message.ID.LocalID = "0" }},
		{"invalid local ID", func(message *model.Message) { message.ID.LocalID = "abc" }},
		{"overflow local ID", func(message *model.Message) { message.ID.LocalID = "4294967296" }},
		{"zero create time", func(message *model.Message) { message.CreateTime = 0 }},
		{"negative create time", func(message *model.Message) { message.CreateTime = -1 }},
		{"overflow create time", func(message *model.Message) { message.CreateTime = math.MaxUint32 + 1 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			message := recallTestMessage()
			c.mutate(&message)
			if _, err := recallRequestForMessage(message); !errors.Is(err, ErrInvalidRecall) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
