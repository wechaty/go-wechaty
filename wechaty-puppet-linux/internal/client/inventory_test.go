package client

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

type staticAvatarDoer struct {
	resp *http.Response
	err  error
}

func (s *staticAvatarDoer) Do(*http.Request) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.resp, nil
}

func TestDownloadAvatarURLValidation(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.SetRGBA(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := buf.Bytes()

	header := make(http.Header)
	header.Set("Content-Length", strconv.Itoa(len(pngBytes)))
	doer := &staticAvatarDoer{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       io.NopCloser(bytes.NewReader(pngBytes)),
	}}
	got, mediaType, err := DownloadAvatarURLWithDoer(context.Background(), "https://wx.qlogo.cn/head/1", doer)
	if err != nil || mediaType != "image/png" || !bytes.Equal(got, pngBytes) {
		t.Fatalf("download = %d bytes, %q, %v", len(got), mediaType, err)
	}

	// Reject gzip content-encoding.
	gzipHeader := make(http.Header)
	gzipHeader.Set("Content-Encoding", "gzip")
	if _, _, err := DownloadAvatarURLWithDoer(context.Background(), "https://wx.qlogo.cn/head/1", &staticAvatarDoer{
		resp: &http.Response{StatusCode: http.StatusOK, Header: gzipHeader, Body: io.NopCloser(bytes.NewReader(pngBytes))},
	}); err == nil {
		t.Fatal("gzip avatar accepted")
	}

	// Reject disallowed host.
	if _, _, err := DownloadAvatarURLWithDoer(context.Background(), "https://evil.invalid/head/1", doer); err == nil {
		t.Fatal("disallowed host accepted")
	}
}

func TestAccountClientInventoryRPCs(t *testing.T) {
	client, err := NewAccountClient(testAccountState(t), AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	baseZero, _ := protobuf.Message(protobuf.Uint(1, 0))
	client.rpc = func(_ context.Context, cgi uint16, path string, _ []byte) ([]byte, error) {
		switch cgi {
		case 851:
			if path != "/cgi-bin/micromsg-bin/initcontact" {
				t.Fatalf("path = %s", path)
			}
			return protobuf.Message(
				protobuf.Bytes(1, baseZero),
				protobuf.Uint(2, 1),
				protobuf.Uint(3, 2),
				protobuf.Uint(4, 0),
				protobuf.Bytes(5, []byte("alice")),
				protobuf.Bytes(5, []byte("room@chatroom")),
			)
		case 182:
			rec, _ := protobuf.Message(
				protobuf.Bytes(1, protobuf.Bytes(1, []byte("alice"))),
				protobuf.Bytes(2, protobuf.Bytes(1, []byte("Alice"))),
				protobuf.Bytes(39, []byte("https://wx.qlogo.cn/a")),
			)
			return protobuf.Message(
				protobuf.Bytes(1, baseZero),
				protobuf.Uint(2, 1),
				protobuf.Bytes(3, rec),
			)
		case 551:
			member, _ := protobuf.Message(
				protobuf.Bytes(1, []byte("alice")),
				protobuf.Bytes(2, []byte("Alice")),
				protobuf.Bytes(3, []byte("AliceRoom")),
				protobuf.Uint(6, 1),
			)
			memberList, _ := protobuf.Message(protobuf.Uint(1, 1), protobuf.Bytes(2, member))
			return protobuf.Message(
				protobuf.Bytes(1, baseZero),
				protobuf.Bytes(2, []byte("room@chatroom")),
				protobuf.Uint(3, 3),
				protobuf.Bytes(4, memberList),
				protobuf.Bytes(5, []byte("alice")),
			)
		case 223:
			return protobuf.Message(
				protobuf.Bytes(1, baseZero),
				protobuf.Bytes(2, []byte("Room Rules")),
				protobuf.Uint(3, 2),
				protobuf.Bytes(4, []byte("alice")),
			)
		default:
			t.Fatalf("unexpected cgi %d", cgi)
			return nil, nil
		}
	}

	page, err := client.InitContacts(context.Background(), 0, 0)
	if err != nil || len(page.Usernames) != 2 {
		t.Fatalf("InitContacts = %+v, %v", page, err)
	}
	contacts, err := client.LookupContacts(context.Background(), []string{"alice"})
	if err != nil || len(contacts) != 1 || contacts[0].Nickname != "Alice" {
		t.Fatalf("LookupContacts = %+v, %v", contacts, err)
	}
	roster, err := client.LookupRoom(context.Background(), "room@chatroom", 0)
	if err != nil || roster.Owner != "alice" || len(roster.Members) != 1 {
		t.Fatalf("LookupRoom = %+v, %v", roster, err)
	}
	detail, err := client.GroupDetail(context.Background(), "room@chatroom")
	if err != nil || detail.Announcement != "Room Rules" {
		t.Fatalf("GroupDetail = %+v, %v", detail, err)
	}
}
