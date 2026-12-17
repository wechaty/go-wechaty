package msgxml

import (
	"errors"
	"testing"
)

func TestMsgXMLSecurityAndParsers(t *testing.T) {
	if _, err := ParseMsg(`<!DOCTYPE foo><msg/>`); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("expected DOCTYPE rejection, got %v", err)
	}

	card, err := ParseLinkCard("21474836480", `<msg><appmsg><title>Go</title><des>Docs</des><type>5</type><url>https://go.dev</url></appmsg></msg>`)
	if err != nil || card.Title != "Go" || card.URL != "https://go.dev" {
		t.Fatalf("ParseLinkCard = %+v, err=%v", card, err)
	}

	loc, err := ParseLocationCard(`<msg><location x="22.3" y="114.1" poiname="Central" label="HK" scale="15"/></msg>`)
	if err != nil || loc.Name != "Central" || loc.Latitude != 22.3 {
		t.Fatalf("ParseLocationCard = %+v, err=%v", loc, err)
	}

	user, err := ParseContactCard(`<msg username="wxid_alice" nickname="Alice"/>`)
	if err != nil || user != "wxid_alice" {
		t.Fatalf("ParseContactCard = %q, err=%v", user, err)
	}

	notice, ok := ParseRecallNotice(`<sysmsg type="revokemsg"><revokemsg><session>wxid_alice</session><newmsgid>123456</newmsgid></revokemsg></sysmsg>`)
	if !ok || notice.Thread != "wxid_alice" || notice.ServerID != "123456" {
		t.Fatalf("ParseRecallNotice = %+v, %v", notice, ok)
	}

	mentions := ParseMentionIDs(`<msgsource><atuserlist>wxid_a,wxid_b,wxid_a</atuserlist></msgsource>`)
	if len(mentions) != 2 || mentions[0] != "wxid_a" || mentions[1] != "wxid_b" {
		t.Fatalf("ParseMentionIDs = %v", mentions)
	}

	ref, ok := ParseReferMessage(`<msg><appmsg><title>reply</title><type>57</type><refermsg><type>1</type><svrid>99</svrid><fromusr>100@chatroom</fromusr><chatusr>wxid_a</chatusr><displayname>A</displayname><content>orig</content></refermsg></appmsg></msg>`)
	if !ok || ref.ReplyTitle != "reply" || ref.RoomID != "100@chatroom" || ref.TalkerID != "wxid_a" || ref.SourceMsgID != "99" {
		t.Fatalf("ParseReferMessage = %+v, %v", ref, ok)
	}
}
