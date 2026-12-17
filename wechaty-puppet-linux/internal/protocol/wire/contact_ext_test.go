package wire

import (
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestPhase4WireCodecs(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Non-empty room announcement (CGI 993)
	annReq, err := RoomSetAnnouncementRequest(profile, 42, "wxid_self", "room@chatroom", "Welcome & enjoy!", 1700000000, strings.Repeat("a", 32), strings.Repeat("b", 32))
	if err != nil {
		t.Fatalf("RoomSetAnnouncementRequest: %v", err)
	}
	af, _ := protobuf.Decode(annReq)
	xmlRaw, _ := protobuf.Data(af, 5)
	if !strings.Contains(string(xmlRaw), "Welcome &amp; enjoy!") {
		t.Fatalf("announcement xml = %q", xmlRaw)
	}

	// 2. Room QR code (CGI 168)
	qrReq, err := RoomQRCodeRequest(profile, 42, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	qf, _ := protobuf.Decode(qrReq)
	if v, _ := protobuf.Scalar(qf, 3); v != 994 {
		t.Fatalf("qr field3 = %d", v)
	}
	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	qrReply, _ := protobuf.Message(
		protobuf.Bytes(1, baseOK),
		protobuf.Bytes(2, protobuf.Buffer([]byte("fake-png"))),
		protobuf.Bytes(9, []byte("https://weixin.qq.com/g/abc123")),
	)
	qr, err := DecodeRoomQRCode(qrReply)
	if err != nil || qr.URL != "https://weixin.qq.com/g/abc123" || string(qr.Image) != "fake-png" {
		t.Fatalf("DecodeRoomQRCode = %+v, %v", qr, err)
	}

	// 3. Contact card profile & XML (type 42) + Location XML (type 48)
	modContact, _ := protobuf.Message(
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("wxid_alice"))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Alice"))),
		protobuf.Uint(5, 2),
		protobuf.Bytes(30, []byte("alice_wx")),
		protobuf.Bytes(39, []byte("https://wx.qlogo.cn/big")),
		protobuf.Bytes(61, []byte("1,5,9")),
	)
	card, err := DecodeContactCardProfile(modContact)
	if err != nil || card.Username != "wxid_alice" || card.Nickname != "Alice" || card.ImageStatus != 3 {
		t.Fatalf("card = %+v, %v", card, err)
	}
	cardXML, err := ContactCardXML(card)
	if err != nil || !strings.Contains(cardXML, `username="wxid_alice"`) {
		t.Fatalf("cardXML = %q, %v", cardXML, err)
	}
	cardReq, err := TypedSendRequest("bob", cardXML, 42, 1700000000, 99, "")
	if err != nil || len(cardReq) == 0 {
		t.Fatalf("TypedSendRequest(42): %v", err)
	}
	locXML, err := LocationXML(22.28552, 114.15769, "Central", "Hong Kong", 15)
	if err != nil || !strings.Contains(locXML, `poiname="Central"`) {
		t.Fatalf("LocationXML = %q, %v", locXML, err)
	}
	if _, err := LocationXML(95, 0, "Bad", "", 15); err == nil {
		t.Fatal("expected error for invalid latitude")
	}

	// 4. Contact labels (CGIs 635, 636, 638, 639 + ModContact field 61)
	ids, err := ContactLabelIDsFromModContact(modContact)
	if err != nil || len(ids) != 3 || ids[0] != 1 || ids[1] != 5 || ids[2] != 9 {
		t.Fatalf("label IDs = %v, %v", ids, err)
	}
	if _, err := AddContactLabelsRequest(profile, 42, []string{"VIP"}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddContactLabelsRequest(profile, 42, []string{"bad,tag"}); err == nil {
		t.Fatal("expected error for comma in label name")
	}
	if _, err := DeleteContactLabelsRequest(profile, 42, []uint32{5}); err != nil {
		t.Fatal(err)
	}
	if _, err := ModifyContactLabelsRequest(profile, 42, []ContactLabelAssignment{{Username: "wxid_alice", LabelIDs: []uint32{1, 5}}}); err != nil {
		t.Fatal(err)
	}
	pair1, _ := protobuf.Message(protobuf.Bytes(1, []byte("VIP")), protobuf.Uint(2, 1))
	pair2, _ := protobuf.Message(protobuf.Bytes(1, []byte("Team")), protobuf.Uint(2, 5))
	listReply, _ := protobuf.Message(
		protobuf.Bytes(1, baseOK),
		protobuf.Uint(2, 2),
		protobuf.Bytes(3, pair1),
		protobuf.Bytes(3, pair2),
	)
	labels, err := DecodeContactLabelList(listReply)
	if err != nil || len(labels) != 2 || labels[0].Name != "VIP" || labels[1].ID != 5 {
		t.Fatalf("DecodeContactLabelList = %+v, %v", labels, err)
	}
}
