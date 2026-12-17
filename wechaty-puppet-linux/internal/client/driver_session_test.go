package client

import (
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestDriverLoginStatusMapping(t *testing.T) {
	cases := map[LoginStatus]driver.LoginStatus{
		LoginPending:   driver.LoginPending,
		LoginScanned:   driver.LoginScanned,
		LoginApproved:  driver.LoginApproved,
		LoginExpired:   driver.LoginExpired,
		LoginCancelled: driver.LoginCancelled,
		LoginRejected:  driver.LoginRejected,
		LoginCompleted: driver.LoginCompleted,
	}
	for in, want := range cases {
		if got := mapLoginStatus(in); got != want {
			t.Fatalf("mapLoginStatus(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestDriverErrorTranslation(t *testing.T) {
	if !errors.Is(translateDriverError(ErrAccountStopped), driver.ErrSessionStopped) {
		t.Fatal("expected ErrSessionStopped")
	}
	if !errors.Is(translateDriverError(ErrMediaUpload), driver.ErrMediaUpload) {
		t.Fatal("expected ErrMediaUpload")
	}
	var rejected *driver.ServiceRejected
	if !errors.As(translateDriverError(&ServiceRejected{Service: "send", Code: -433}), &rejected) || rejected.Code != -433 {
		t.Fatalf("unexpected rejected translation: %v", rejected)
	}
}

func TestDecodeSyncBatchCommands(t *testing.T) {
	// Command 5 (AddMsg): From=alice, To=self, Type=1, Content="hi", CreateTime=1700000000, NewMsgId=42
	addMsg, err := protobuf.Message(
		protobuf.Uint(1, 7),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("wxid_alice"))),
		protobuf.Bytes(3, protobuf.Bytes(1, []byte("wxid_self"))),
		protobuf.Uint(4, 1),
		protobuf.Bytes(5, protobuf.Bytes(1, []byte("hi"))),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, 0),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
		protobuf.Uint(9, 1700000000),
		protobuf.Bytes(10, []byte("<msgsource><atuserlist>wxid_self</atuserlist></msgsource>")),
		protobuf.Uint(12, 42),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Command 2 (ModContact)
	modContact, err := protobuf.Message(
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("wxid_bob"))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Bob"))),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Command 4 (DelContact)
	delContact, err := protobuf.Message(
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("wxid_gone"))),
	)
	if err != nil {
		t.Fatal(err)
	}

	out := decodeSyncBatch(SyncBatch{
		Cursor:       []byte("c1"),
		Continuation: true,
		Commands: []SyncCommand{
			{ID: 5, Payload: addMsg},
			{ID: 2, Payload: modContact},
			{ID: 4, Payload: delContact},
			{ID: 5, Payload: []byte{0xff}}, // malformed -> warning, page stays valid
		},
	}, "wxid_self")

	if string(out.Cursor) != "c1" || !out.Continuation {
		t.Fatalf("cursor/continuation mismatch: %+v", out)
	}
	if len(out.Messages) != 1 || out.Messages[0].Peer != "wxid_alice" || out.Messages[0].DedupeKey != "server:wxid_alice:42" {
		t.Fatalf("messages = %+v", out.Messages)
	}
	if out.Messages[0].Source == "" {
		t.Fatal("expected MsgSource preserved")
	}
	if len(out.Contacts) != 1 || out.Contacts[0].Username != "wxid_bob" || out.Contacts[0].Nickname != "Bob" {
		t.Fatalf("contacts = %+v", out.Contacts)
	}
	if len(out.DeletedContacts) != 1 || out.DeletedContacts[0] != "wxid_gone" {
		t.Fatalf("deleted = %+v", out.DeletedContacts)
	}
	if len(out.Warnings) != 1 {
		t.Fatalf("warnings = %v", out.Warnings)
	}
}
