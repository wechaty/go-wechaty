package puppetlinux

import (
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const recallControlXMLText = `<sysmsg type="revokemsg"><revokemsg>` +
	`<session>alice</session><msgid>12</msgid><newmsgid>500043327888834838</newmsgid>` +
	`<replacemsg><![CDATA["alice" recalled a message]]></replacemsg></revokemsg></sysmsg>`

func TestParseRecallNotice(t *testing.T) {
	notice, ok := parseRecallNotice(recallControlXMLText)
	if !ok || notice.Thread != "alice" || notice.ServerID != "500043327888834838" {
		t.Fatalf("notice = %+v, %t", notice, ok)
	}
	notice, ok = parseRecallNotice("alice:\n" + recallControlXMLText)
	if !ok || notice.Thread != "alice" {
		t.Fatalf("group notice = %+v, %t", notice, ok)
	}
}

func TestParseRecallNoticeRejectsInvalidForms(t *testing.T) {
	cases := map[string]string{
		"wrong type": `<sysmsg type="other"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"missing type": `<sysmsg><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"wrong root": `<msg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid></revokemsg></msg>`,
		"namespace": `<sysmsg xmlns="urn:x" type="revokemsg"><revokemsg>` +
			`<session>alice</session><newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"unknown child": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><secret>x</secret></revokemsg></sysmsg>`,
		"duplicate session": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<session>alice</session><newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"missing session": `<sysmsg type="revokemsg"><revokemsg><newmsgid>1</newmsgid>` +
			`</revokemsg></sysmsg>`,
		"whitespace session": `<sysmsg type="revokemsg"><revokemsg><session>bad session</session>` +
			`<newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"zero newmsgid": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>0</newmsgid></revokemsg></sysmsg>`,
		"leading zero newmsgid": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>01</newmsgid></revokemsg></sysmsg>`,
		"overflow newmsgid": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>18446744073709551616</newmsgid></revokemsg></sysmsg>`,
		"replacemsg child": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><replacemsg><x/></replacemsg></revokemsg></sysmsg>`,
		"replacemsg control": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><replacemsg>bad&#1;</replacemsg></revokemsg></sysmsg>`,
		"announcement content": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><announcement_id>1</announcement_id></revokemsg></sysmsg>`,
		"announcement with time": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><announcement_id/><revoketime>1</revoketime></revokemsg></sysmsg>`,
		"doctype": `<!DOCTYPE sysmsg><sysmsg type="revokemsg"><revokemsg>` +
			`<session>alice</session><newmsgid>1</newmsgid></revokemsg></sysmsg>`,
		"oversized": `<sysmsg type="revokemsg"><revokemsg><session>alice</session>` +
			`<newmsgid>1</newmsgid><replacemsg>` +
			strings.Repeat("a", maxRecallXMLBytes) + `</replacemsg></revokemsg></sysmsg>`,
		"group prefix whitespace": "bad alice:\n" + recallControlXMLText,
		"group prefix room":       "room@chatroom:\n" + recallControlXMLText,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := parseRecallNotice(text); ok {
				t.Fatalf("invalid notice accepted: %q", text)
			}
		})
	}
}

func TestSyncRecallMapsOriginalMessage(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	peer := "alice"
	server := "500043327888834838"
	original := model.Message{
		ID: model.MessageID{
			Database: "sync",
			Table:    "Msg_00000000000000000000000000000001",
			LocalID:  "7",
		},
		ServerID:   &server,
		Peer:       &peer,
		Type:       1,
		LocalType:  "1",
		CreateTime: 1700000000,
	}
	p.store.put(original, "")
	text := recallControlXMLText
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      peer,
		Type:      10002,
		Text:      &text,
		CreatedAt: time.Unix(1700000001, 0),
		DedupeKey: "server:alice:10002",
	})
	recalled := p.store.list()[1]
	payload, err := p.MessageRawPayload(recalled.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if payload.Type.String() != "MessageTypeRecalled" || payload.Text != original.ID.String() ||
		payload.RoomId != "" {
		t.Fatalf("recall payload = %+v", payload)
	}
}

func TestSyncRecallMapsGroupEnvelope(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	peer := "room@chatroom"
	server := "500043327888834838"
	original := model.Message{
		ID: model.MessageID{
			Database: "sync",
			Table:    "Msg_00000000000000000000000000000002",
			LocalID:  "8",
		},
		ServerID:   &server,
		Peer:       &peer,
		Type:       1,
		LocalType:  "1",
		CreateTime: 1700000000,
	}
	p.store.put(original, "")
	text := "alice:\n" + strings.Replace(recallControlXMLText,
		"<session>alice</session>", "<session>room@chatroom</session>", 1)
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      peer,
		Type:      10002,
		Text:      &text,
		CreatedAt: time.Unix(1700000001, 0),
		DedupeKey: "server:room:10002",
	})
	recalled := p.store.list()[1]
	payload, err := p.MessageRawPayload(recalled.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if payload.Text != original.ID.String() || payload.RoomId != peer {
		t.Fatalf("group recall payload = %+v", payload)
	}
}

func TestSyncRecallFallsBackToProfile(t *testing.T) {
	profile := newFakeProfile()
	peer := "alice"
	server := "500043327888834838"
	profile.message.Peer = &peer
	profile.message.ServerID = &server
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	text := recallControlXMLText
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      peer,
		Type:      10002,
		Text:      &text,
		CreatedAt: time.Unix(1700000001, 0),
		DedupeKey: "server:alice:10002",
	})
	recalled := p.store.list()[0]
	payload, err := p.MessageRawPayload(recalled.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if payload.Text != profile.message.ID.String() {
		t.Fatalf("recall target = %q, want %q", payload.Text, profile.message.ID.String())
	}
}

func TestSyncRecallKeepsServerIDWhenTargetMissing(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	text := recallControlXMLText
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      "alice",
		Type:      10002,
		Text:      &text,
		CreatedAt: time.Unix(1700000001, 0),
		DedupeKey: "server:alice:10002",
	})
	recalled := p.store.list()[0]
	payload, err := p.MessageRawPayload(recalled.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if payload.Text != "500043327888834838" {
		t.Fatalf("recall target = %q", payload.Text)
	}
}
