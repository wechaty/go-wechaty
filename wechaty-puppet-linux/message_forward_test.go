package puppetlinux

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

type forwardTestProfile struct {
	*fakeProfile
	requestedQualities []model.ImageQuality
	cachedFileCalls    int
	failAllImages      bool
	failArtworkOnly    bool
}

func (f *forwardTestProfile) CachedImage(id model.MessageID, quality model.ImageQuality) (model.CachedImage, error) {
	f.requestedQualities = append(f.requestedQualities, quality)
	if f.failAllImages {
		return model.CachedImage{}, model.ErrImageQualityUnavailable
	}
	if f.failArtworkOnly && quality == model.ImageQualityOriginal {
		return model.CachedImage{}, model.ErrImageQualityUnavailable
	}
	return f.fakeProfile.CachedImage(id, quality)
}

func (f *forwardTestProfile) CachedFile(id model.MessageID) (model.CachedBytes, error) {
	f.cachedFileCalls++
	return f.fakeProfile.CachedFile(id)
}

type forwardOverrideExtendedSession struct {
	*fakeExtendedRuntime
	receipt driver.AppSendReceipt
	err     error
}

func (f *forwardOverrideExtendedSession) ForwardAppMessage(_ context.Context, _, rawXML string, _ driver.SendOptions) (driver.AppSendReceipt, string, error) {
	f.forwardedXML = rawXML
	return f.receipt, rawXML, f.err
}

func syncSingleTestMessage(t *testing.T, p *PuppetLinux, msg driver.SyncMessage) string {
	t.Helper()
	p.handleSyncMessage(msg)
	msgs := p.store.list()
	if len(msgs) == 0 {
		t.Fatal("expected synced message in outbox/store")
	}
	return msgs[len(msgs)-1].ID.String()
}

func TestMessageForwardValidationAndUnsupported(t *testing.T) {
	rt := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.MessageForward("", "m1"); err == nil || !strings.Contains(err.Error(), "empty forward") {
		t.Fatalf("empty conversationID err = %v", err)
	}
	if _, err := p.MessageForward("bob", ""); err == nil || !strings.Contains(err.Error(), "empty forward") {
		t.Fatalf("empty messageID err = %v", err)
	}
	if _, err := p.MessageForward("bob", "missing-id"); err == nil {
		t.Fatal("unknown messageID err = nil, want error")
	}

	sysID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("9000"),
		Type:            10000,
		Text:            syncString("system notice"),
		CreatedAt:       time.Unix(1700000000, 0),
		DedupeKey:       "fwd-sys-1",
	})
	if _, err := p.MessageForward("bob", sysID); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported type 10000 err = %v, want ErrUnsupported", err)
	}
}

func TestMessageForwardTextAndReferQuote(t *testing.T) {
	rt := &fakeExtendedRuntime{
		fakeRuntime: fakeRuntime{
			sendResult: driver.SendReceipt{
				Accepted:                   true,
				ServerMessageID:            syncString("9101"),
				ReturnedDestinationMatches: true,
				ReturnedClientIDMatches:    true,
			},
		},
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}

	textID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("9101a"),
		Type:            1,
		Text:            syncString("hello forward"),
		CreatedAt:       time.Unix(1700000001, 0),
		DedupeKey:       "fwd-text-1",
	})
	fwdTextID, err := p.MessageForward("bob", textID)
	if err != nil || fwdTextID == "" {
		t.Fatalf("MessageForward text = (%q, %v)", fwdTextID, err)
	}
	if rt.sendDestination != "bob" || rt.sendContent != "hello forward" || rt.forwardedXML != "" {
		t.Fatalf("unexpected text forward state: dest=%q content=%q xml=%q", rt.sendDestination, rt.sendContent, rt.forwardedXML)
	}

	quoteXML := `<msg><appmsg><title>Quoted reply text</title><type>57</type><refermsg><type>1</type><svrid>55555</svrid><fromusr>room@chatroom</fromusr><chatusr>alice</chatusr><displayname>Alice</displayname><content>Original</content><createtime>1700000000</createtime></refermsg></appmsg></msg>`
	quoteID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer:            "room@chatroom",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("9101b"),
		Type:            49,
		Text:            &quoteXML,
		CreatedAt:       time.Unix(1700000002, 0),
		DedupeKey:       "fwd-quote-1",
	})
	fwdQuoteID, err := p.MessageForward("carol", quoteID)
	if err != nil || fwdQuoteID == "" {
		t.Fatalf("MessageForward quote = (%q, %v)", fwdQuoteID, err)
	}
	if rt.sendDestination != "carol" || rt.sendContent != "Quoted reply text" || rt.forwardedXML != "" {
		t.Fatalf("expected subtype-57 refer to forward via SendText, got dest=%q content=%q xml=%q", rt.sendDestination, rt.sendContent, rt.forwardedXML)
	}
}

func TestMessageForwardURLAndMiniProgram(t *testing.T) {
	rt := &fakeRuntime{
		appResult: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("9102"),
			ClientIDMatches: true,
		},
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}

	urlXML := `<msg><appmsg><title>Doc</title><des>Desc</des><type>5</type><url>https://example.com</url></appmsg></msg>`
	urlID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("9102a"),
		Type:            49,
		Text:            &urlXML,
		CreatedAt:       time.Unix(1700000003, 0),
		DedupeKey:       "fwd-url-1",
	})
	fwdURLID, err := p.MessageForward("bob", urlID)
	if err != nil || fwdURLID == "" {
		t.Fatalf("MessageForward URL = (%q, %v)", fwdURLID, err)
	}
	if rt.appCalls != 1 || rt.appDestination != "bob" || !strings.Contains(rt.appContent, "https://example.com") {
		t.Fatalf("unexpected SendApp state: calls=%d dest=%q content=%q", rt.appCalls, rt.appDestination, rt.appContent)
	}

	mpXML := `<msg><appmsg><title>Mini</title><type>33</type></appmsg></msg>`
	mpID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer:            "alice",
		SenderID:        syncString("alice"),
		ServerMessageID: syncString("9102b"),
		Type:            49,
		Text:            &mpXML,
		CreatedAt:       time.Unix(1700000004, 0),
		DedupeKey:       "fwd-mp-1",
	})
	if _, err := p.MessageForward("bob", mpID); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("MessageForward MiniProgram err = %v, want ErrUnsupported", err)
	}
}

func TestMessageForwardImageBoxTiers(t *testing.T) {
	imgBytes := testImagePayload(t, "png", 8, 8)
	newImagePuppet := func(t *testing.T, prof *forwardTestProfile) (*PuppetLinux, *fakeRuntime, string) {
		t.Helper()
		imgID := model.MessageID{Database: "message/message_0.db", Table: "Msg_00000000000000000000000000000001", LocalID: "201"}
		prof.fakeProfile.imageMessage = &model.Message{
			ID:   imgID,
			Type: 3,
		}
		prof.fakeProfile.cachedImage = model.CachedImage{
			Media:   model.CachedBytes{MediaType: "image/png", Bytes: imgBytes},
			Quality: model.VerifiedImageOriginal,
			Width:   8,
			Height:  8,
		}
		rt := &fakeRuntime{
			imageResult: driver.ImageSendReceipt{
				AppSendReceipt: driver.AppSendReceipt{
					Accepted:        true,
					ServerMessageID: syncString("9103"),
					ClientIDMatches: true,
				},
				Content: "<msg><img/></msg>",
			},
		}
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt, profile: prof})
		if err != nil {
			t.Fatal(err)
		}
		return p, rt, imgID.String()
	}

	t.Run("artwork tier succeeds first", func(t *testing.T) {
		prof := &forwardTestProfile{fakeProfile: newFakeProfile()}
		p, rt, msgID := newImagePuppet(t, prof)
		fwdID, err := p.MessageForward("bob", msgID)
		if err != nil || fwdID == "" {
			t.Fatalf("MessageForward artwork = (%q, %v)", fwdID, err)
		}
		if rt.imageCalls != 1 || rt.imageDestination != "bob" || !bytes.Equal(rt.imageData, imgBytes) {
			t.Fatalf("unexpected image send: calls=%d dest=%q len=%d", rt.imageCalls, rt.imageDestination, len(rt.imageData))
		}
		if len(prof.requestedQualities) != 1 || prof.requestedQualities[0] != model.ImageQualityOriginal {
			t.Fatalf("requestedQualities = %v, want [Original]", prof.requestedQualities)
		}
	})

	t.Run("hd tier fallback when artwork unavailable", func(t *testing.T) {
		prof := &forwardTestProfile{fakeProfile: newFakeProfile(), failArtworkOnly: true}
		p, rt, msgID := newImagePuppet(t, prof)
		fwdID, err := p.MessageForward("bob", msgID)
		if err != nil || fwdID == "" {
			t.Fatalf("MessageForward HD fallback = (%q, %v)", fwdID, err)
		}
		if rt.imageCalls != 1 {
			t.Fatalf("imageCalls = %d, want 1", rt.imageCalls)
		}
		if len(prof.requestedQualities) != 2 ||
			prof.requestedQualities[0] != model.ImageQualityOriginal ||
			prof.requestedQualities[1] != model.ImageQualityBest {
			t.Fatalf("requestedQualities = %v, want [Original Best]", prof.requestedQualities)
		}
	})

	t.Run("falls back to MessageFile and propagates error when all tiers unavailable", func(t *testing.T) {
		prof := &forwardTestProfile{fakeProfile: newFakeProfile(), failAllImages: true}
		p, rt, msgID := newImagePuppet(t, prof)
		if _, err := p.MessageForward("bob", msgID); !errors.Is(err, model.ErrImageQualityUnavailable) {
			t.Fatalf("MessageForward all tiers unavailable = %v, want ErrImageQualityUnavailable", err)
		}
		if rt.imageCalls != 0 {
			t.Fatalf("imageCalls = %d, want 0", rt.imageCalls)
		}
		// Artwork (Original), HD (Best), then MessageFile -> profileMessageFile (Best)
		if len(prof.requestedQualities) != 3 {
			t.Fatalf("requestedQualities = %v, want 3 attempts across tiers", prof.requestedQualities)
		}
	})
}

func TestMessageForwardAttachmentVideoAndAudio(t *testing.T) {
	var silkBuf bytes.Buffer
	silkBuf.WriteByte(2)
	silkBuf.WriteString("#!SILK_V3")
	_ = binary.Write(&silkBuf, binary.LittleEndian, int16(4))
	silkBuf.Write([]byte{1, 2, 3, 4})

	rt := &fakeMediaRuntime{
		fakeRuntime: fakeRuntime{
			fileResult: driver.FileSendReceipt{
				AppSendReceipt: driver.AppSendReceipt{
					Accepted:        true,
					ServerMessageID: syncString("9104"),
					ClientIDMatches: true,
				},
				Content: "<appmsg/>",
			},
		},
		fileBytes:  []byte("%PDF-1.7 forward"),
		videoBytes: []byte("fake-mp4-forward"),
		voiceBytes: silkBuf.Bytes(),
	}
	p, err := newWithDriver(Options{
		DisableSync:     true,
		VoiceTranscoder: fakeTranscoder{silk: silkBuf.Bytes(), dur: 1200},
	}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}

	attID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9201"),
		Type: 49, Text: syncString(`<msg><appmsg><title>spec.pdf</title><type>6</type><appattach><cdnattachurl>f1</cdnattachurl><aeskey>00112233445566778899aabbccddeeff</aeskey></appattach></appmsg></msg>`),
		CreatedAt: time.Unix(1700000010, 0), DedupeKey: "fwd-att-1",
	})
	vidID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9202"),
		Type: 43, Text: syncString(`<msg><videomsg aeskey="00112233445566778899aabbccddeeff" cdnvideourl="v1" /></msg>`),
		CreatedAt: time.Unix(1700000011, 0), DedupeKey: "fwd-vid-1",
	})
	audID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9203"),
		Type: 34, Text: syncString(`<msg><voicemsg length="20" voicelength="1000" /></msg>`),
		CreatedAt: time.Unix(1700000012, 0), DedupeKey: "fwd-aud-1",
	})

	if id, err := p.MessageForward("bob", attID); err != nil || id == "" {
		t.Fatalf("MessageForward attachment = (%q, %v)", id, err)
	}
	if rt.fileCalls != 1 || rt.fakeRuntime.fileCalls != 1 || rt.fileDestination != "bob" || rt.fileName != "spec.pdf" || string(rt.fileData) != "%PDF-1.7 forward" {
		t.Fatalf("attachment forward state: download=%d send=%d dest=%q name=%q", rt.fileCalls, rt.fakeRuntime.fileCalls, rt.fileDestination, rt.fileName)
	}

	if id, err := p.MessageForward("bob", vidID); err != nil || id == "" {
		t.Fatalf("MessageForward video = (%q, %v)", id, err)
	}
	if rt.videoCalls != 1 || string(rt.sentVideoData) != "fake-mp4-forward" {
		t.Fatalf("video forward state: videoCalls=%d sent=%q", rt.videoCalls, rt.sentVideoData)
	}

	if id, err := p.MessageForward("bob", audID); err != nil || id == "" {
		t.Fatalf("MessageForward audio = (%q, %v)", id, err)
	}
	if rt.voiceCalls != 1 || !bytes.Equal(rt.sentVoiceData, silkBuf.Bytes()) {
		t.Fatalf("audio forward state: voiceCalls=%d sentLen=%d", rt.voiceCalls, len(rt.sentVoiceData))
	}
}

func TestMessageForwardContactAndLocation(t *testing.T) {
	rt := &fakeExtendedRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}

	cardID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9301"),
		Type: 42, Text: syncString(`<?xml version="1.0"?><msg username="wxid_card" nickname="Card User" />`),
		CreatedAt: time.Unix(1700000020, 0), DedupeKey: "fwd-card-1",
	})
	if id, err := p.MessageForward("bob", cardID); err != nil || id == "" || rt.sentCardContact != "wxid_card" {
		t.Fatalf("MessageForward contact = (%q, %v), sentCard=%q", id, err, rt.sentCardContact)
	}

	locID := syncSingleTestMessage(t, p, driver.SyncMessage{
		Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9302"),
		Type: 48, Text: syncString(`<msg><location x="22.28552" y="114.15769" scale="15" label="HK" poiname="Central"/></msg>`),
		CreatedAt: time.Unix(1700000021, 0), DedupeKey: "fwd-loc-1",
	})
	if id, err := p.MessageForward("bob", locID); err != nil || id == "" || rt.sentLocation.Name != "Central" {
		t.Fatalf("MessageForward location = (%q, %v), sentLoc=%+v", id, err, rt.sentLocation)
	}
}

func TestTryForwardNativeAppMsgErrorsAndRejections(t *testing.T) {
	historyXML := `<msg><appmsg><title>History</title><type>19</type><des>2 items</des></appmsg></msg>`
	cases := []struct {
		name    string
		receipt driver.AppSendReceipt
		err     error
		check   func(t *testing.T, err error)
	}{
		{
			name: "session stopped",
			err:  driver.ErrSessionStopped,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, driver.ErrSessionStopped) {
					t.Fatalf("err = %v, want ErrSessionStopped", err)
				}
			},
		},
		{
			name: "service rejected error",
			err:  &driver.ServiceRejected{Service: "sendappmsg", Code: -44},
			check: func(t *testing.T, err error) {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != -44 {
					t.Fatalf("err = %v, want ServiceRejected(-44)", err)
				}
			},
		},
		{
			name: "generic transport error",
			err:  errors.New("socket reset"),
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrSendUncertain) {
					t.Fatalf("err = %v, want ErrSendUncertain", err)
				}
			},
		},
		{
			name:    "receipt not accepted",
			receipt: driver.AppSendReceipt{Accepted: false, ServiceCode: -51},
			check: func(t *testing.T, err error) {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != -51 {
					t.Fatalf("err = %v, want ServiceRejected(-51)", err)
				}
			},
		},
		{
			name:    "nil server message ID",
			receipt: driver.AppSendReceipt{Accepted: true, ServerMessageID: nil, ClientIDMatches: true},
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrSendUncertain) {
					t.Fatalf("err = %v, want ErrSendUncertain", err)
				}
			},
		},
		{
			name:    "client ID mismatch",
			receipt: driver.AppSendReceipt{Accepted: true, ServerMessageID: syncString("888"), ClientIDMatches: false},
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrSendUncertain) {
					t.Fatalf("err = %v, want ErrSendUncertain", err)
				}
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sess := &forwardOverrideExtendedSession{
				fakeExtendedRuntime: &fakeExtendedRuntime{},
				receipt:             tc.receipt,
				err:                 tc.err,
			}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: sess})
			if err != nil {
				t.Fatal(err)
			}
			msgID := syncSingleTestMessage(t, p, driver.SyncMessage{
				Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("9401"),
				Type: 49, Text: &historyXML, CreatedAt: time.Unix(1700000030, 0), DedupeKey: "fwd-app-" + tc.name,
			})
			_, err = p.MessageForward("bob", msgID)
			if err == nil {
				t.Fatal("MessageForward() error = nil, want non-nil")
			}
			tc.check(t, err)
		})
	}
}
