package client

import (
	"context"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

func TestAccountClientPhase4ExtendedRPCs(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	client.rpc = func(_ context.Context, cgi uint16, path string, req []byte) ([]byte, error) {
		switch cgi {
		case 993:
			return protobuf.Message(protobuf.Bytes(1, baseOK))
		case 168:
			return protobuf.Message(
				protobuf.Bytes(1, baseOK),
				protobuf.Bytes(9, []byte("https://weixin.qq.com/g/testroom")),
			)
		case 182:
			modContact, _ := protobuf.Message(
				protobuf.Bytes(1, protobuf.Bytes(1, []byte("alice"))),
				protobuf.Bytes(2, protobuf.Bytes(1, []byte("Alice"))),
				protobuf.Bytes(61, []byte("1,2")),
			)
			return protobuf.Message(
				protobuf.Bytes(1, baseOK),
				protobuf.Uint(2, 1),
				protobuf.Bytes(3, modContact),
				protobuf.Int32(4, 0),
			)
		case 522:
			f, _ := protobuf.Decode(req)
			itemRaw, _ := protobuf.Data(f, 2)
			item, _ := protobuf.Decode(itemRaw)
			destRaw, _ := protobuf.Data(item, 1)
			destFields, _ := protobuf.Decode(destRaw)
			dest, _ := protobuf.Data(destFields, 1)
			cid, _ := protobuf.Scalar(item, 5)
			respItem, _ := protobuf.Message(
				protobuf.Int32(1, 0),
				protobuf.Bytes(2, protobuf.Bytes(1, dest)),
				protobuf.Uint(3, 1),
				protobuf.Uint(4, cid),
				protobuf.Uint(5, 1700000000),
				protobuf.Uint(6, 0),
				protobuf.Uint(7, 42),
				protobuf.Uint(8, 998877),
			)
			return protobuf.Message(
				protobuf.Bytes(1, baseOK),
				protobuf.Uint(2, 1),
				protobuf.Bytes(3, respItem),
			)
		case 222:
			return protobuf.Message(
				protobuf.Bytes(1, baseOK),
				protobuf.Bytes(4, []byte("fwd-key-1")),
				protobuf.Uint(5, 1),
				protobuf.Uint(7, 1700000000),
				protobuf.Uint(9, 776655),
			)
		case 639, 635:
			p1, _ := protobuf.Message(protobuf.Bytes(1, []byte("VIP")), protobuf.Uint(2, 1))
			return protobuf.Message(protobuf.Bytes(1, baseOK), protobuf.Uint(2, 1), protobuf.Bytes(3, p1))
		case 636, 638:
			return protobuf.Message(protobuf.Bytes(1, baseOK))
		default:
			t.Fatalf("unexpected cgi %d (%s)", cgi, path)
			return nil, nil
		}
	}

	if res, err := client.SetRoomAnnouncement(context.Background(), "room@chatroom", "Hello team"); err != nil || !res.Accepted {
		t.Fatalf("SetRoomAnnouncement = %+v, %v", res, err)
	}
	if qr, err := client.RoomQRCode(context.Background(), "room@chatroom"); err != nil || qr.URL != "https://weixin.qq.com/g/testroom" {
		t.Fatalf("RoomQRCode = %+v, %v", qr, err)
	}
	cardRes, cardXML, err := client.SendContactCard(context.Background(), "bob", "alice", SendTextOptions{IdempotencyKey: "card-1", CreatedAt: 1700000000})
	if err != nil || !cardRes.Accepted || !strings.Contains(cardXML, `username="alice"`) {
		t.Fatalf("SendContactCard = %+v, %q, %v", cardRes, cardXML, err)
	}
	locRes, locXML, err := client.SendLocation(context.Background(), "bob", 22.3, 114.2, "HK", "Central", 15, SendTextOptions{IdempotencyKey: "loc-1", CreatedAt: 1700000000})
	if err != nil || !locRes.Accepted || !strings.Contains(locXML, `poiname="HK"`) {
		t.Fatalf("SendLocation = %+v, %q, %v", locRes, locXML, err)
	}
	fwdRes, _, err := client.ForwardAppMessage(context.Background(), "bob", `<msg><appmsg><type>5</type><title>Link</title></appmsg></msg>`, SendAppOptions{IdempotencyKey: "fwd-key-1", CreatedAt: 1700000000})
	if err != nil || !fwdRes.Accepted || fwdRes.ServerMessageID == nil || *fwdRes.ServerMessageID != "776655" {
		t.Fatalf("ForwardAppMessage = %+v, %v", fwdRes, err)
	}
	labels, err := client.ListContactLabels(context.Background())
	if err != nil || len(labels) != 1 || labels[0].Name != "VIP" {
		t.Fatalf("ListContactLabels = %+v, %v", labels, err)
	}
	ids, err := client.ContactLabelIDs(context.Background(), "alice")
	if err != nil || len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("ContactLabelIDs = %v, %v", ids, err)
	}
	if _, err := client.AddContactLabels(context.Background(), []string{"VIP"}); err != nil {
		t.Fatal(err)
	}
	if err := client.SetContactLabels(context.Background(), "alice", []uint32{1}); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteContactLabels(context.Background(), []uint32{1}); err != nil {
		t.Fatal(err)
	}
	_ = wire.ClientMessageID([]byte("ok"))
}
