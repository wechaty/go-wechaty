package puppetlinux

import (
	"errors"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func shareTestPayload() *schemas.UrlLinkPayload {
	return &schemas.UrlLinkPayload{
		Title:        "A <title> & preview",
		Description:  "Line one\nLine two & more",
		Url:          "https://example.invalid/a?x=1&y=2",
		ThumbnailUrl: "https://example.invalid/thumb.jpg?a=1&b=2",
	}
}

func TestMessageSendURL(t *testing.T) {
	runtime := &fakeRuntime{appResult: driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("999"),
		ClientIDMatches: true,
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	payload := shareTestPayload()
	id, err := p.MessageSendURL("alice", payload)
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || runtime.appDestination != "alice" || runtime.appKey == "" ||
		runtime.appCreatedAt.IsZero() {
		t.Fatalf("send = %q, %+v", id, runtime)
	}
	const wantXML = `<appmsg appid="" sdkver="0">` +
		`<title>A &lt;title&gt; &amp; preview</title>` +
		"<des>Line one\nLine two &amp; more</des>" +
		`<action>view</action><type>5</type><showtype>0</showtype>` +
		`<url>https://example.invalid/a?x=1&amp;y=2</url><lowurl></lowurl>` +
		`<thumburl>https://example.invalid/thumb.jpg?a=1&amp;b=2</thumburl>` +
		`<sourceusername></sourceusername><sourcedisplayname></sourcedisplayname>` +
		`</appmsg><fromusername>wxid_synthetic</fromusername>`
	if runtime.appContent != wantXML {
		t.Fatalf("content = %q", runtime.appContent)
	}
	raw, err := p.MessageRawPayload(id)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Type != schemas.MessageTypeURL || raw.TalkerId != "wxid_synthetic" ||
		raw.ListenerId != "alice" || !strings.Contains(raw.Text, "<msg><appmsg") {
		t.Fatalf("raw = %+v", raw)
	}
	read, err := p.MessageURL(id)
	if err != nil {
		t.Fatal(err)
	}
	if *read != *payload {
		t.Fatalf("read = %+v", read)
	}
}

func TestMessageSendURLMinimalCard(t *testing.T) {
	runtime := &fakeRuntime{appResult: driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("1000"),
		ClientIDMatches: true,
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	id, err := p.MessageSendURL("room@chatroom", &schemas.UrlLinkPayload{
		Title: "Title",
		Url:   "https://example.invalid/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(runtime.appContent, "<des></des><action>view</action>") ||
		!strings.Contains(runtime.appContent, "<thumburl></thumburl>") {
		t.Fatalf("content = %q", runtime.appContent)
	}
	read, err := p.MessageURL(id)
	if err != nil {
		t.Fatal(err)
	}
	if read.Title != "Title" || read.Description != "" || read.Url != "https://example.invalid/" ||
		read.ThumbnailUrl != "" {
		t.Fatalf("read = %+v", read)
	}
	raw, err := p.MessageRawPayload(id)
	if err != nil {
		t.Fatal(err)
	}
	if raw.RoomId != "room@chatroom" || raw.TalkerId != "wxid_synthetic" {
		t.Fatalf("raw = %+v", raw)
	}
}

func TestMessageSendURLWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MessageSendURL("alice", shareTestPayload()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
	if _, err := p.MessageSendURL("alice", &schemas.UrlLinkPayload{}); !errors.Is(err, ErrInvalidShare) {
		t.Fatalf("invalid payload error = %v", err)
	}
}

func TestMessageSendURLInvalid(t *testing.T) {
	cases := []struct {
		name        string
		destination string
		payload     *schemas.UrlLinkPayload
		sender      string
	}{
		{"nil payload", "alice", nil, ""},
		{"empty destination", "", shareTestPayload(), ""},
		{"space in destination", "bad id", shareTestPayload(), ""},
		{"newline in destination", "bad\nid", shareTestPayload(), ""},
		{"long destination", strings.Repeat("a", maxShareDestinationBytes+1), shareTestPayload(), ""},
		{"invalid UTF-8 destination", string([]byte{0xff}), shareTestPayload(), ""},
		{"blank title", "alice", &schemas.UrlLinkPayload{Title: " \t\n", Url: "https://example.invalid/"}, ""},
		{"control title", "alice", &schemas.UrlLinkPayload{Title: "bad\x01title", Url: "https://example.invalid/"}, ""},
		{"long title", "alice", &schemas.UrlLinkPayload{Title: strings.Repeat("a", maxShareTitleBytes+1), Url: "https://example.invalid/"}, ""},
		{"invalid UTF-8 title", "alice", &schemas.UrlLinkPayload{Title: string([]byte{0xff}), Url: "https://example.invalid/"}, ""},
		{"control description", "alice", &schemas.UrlLinkPayload{Title: "Title", Description: "bad\x01", Url: "https://example.invalid/"}, ""},
		{"long description", "alice", &schemas.UrlLinkPayload{Title: "Title", Description: strings.Repeat("a", maxShareDescriptionBytes+1), Url: "https://example.invalid/"}, ""},
		{"missing URL", "alice", &schemas.UrlLinkPayload{Title: "Title"}, ""},
		{"non-http URL", "alice", &schemas.UrlLinkPayload{Title: "Title", Url: "javascript:alert(1)"}, ""},
		{"URL credentials", "alice", &schemas.UrlLinkPayload{Title: "Title", Url: "https://user:pass@example.invalid/"}, ""},
		{"private thumbnail", "alice", &schemas.UrlLinkPayload{Title: "Title", Url: "https://example.invalid/", ThumbnailUrl: "http://127.0.0.1/thumb.jpg"}, ""},
		{"thumbnail fragment", "alice", &schemas.UrlLinkPayload{Title: "Title", Url: "https://example.invalid/", ThumbnailUrl: "https://example.invalid/thumb.jpg#fragment"}, ""},
		{"thumbnail port", "alice", &schemas.UrlLinkPayload{Title: "Title", Url: "https://example.invalid/", ThumbnailUrl: "https://example.invalid:8443/thumb.jpg"}, ""},
		{"invalid sender", "alice", shareTestPayload(), "bad\nsender"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{ownUsername: c.sender}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			if _, err := p.MessageSendURL(c.destination, c.payload); !errors.Is(err, ErrInvalidShare) {
				t.Fatalf("error = %v", err)
			}
			if runtime.appCalls != 0 {
				t.Fatal("invalid share was submitted")
			}
		})
	}
}

func TestMessageSendURLOutcomes(t *testing.T) {
	cases := []struct {
		name      string
		result    driver.AppSendReceipt
		err       error
		want      error
		uncertain bool
	}{
		{"rejected", driver.AppSendReceipt{Accepted: false, ServiceCode: 7}, nil, nil, false},
		{"uncorrelated", driver.AppSendReceipt{Accepted: true, ServerMessageID: syncString("1")}, nil, ErrSendUncertain, true},
		{"missing server ID", driver.AppSendReceipt{Accepted: true, ClientIDMatches: true}, nil, ErrSendUncertain, true},
		{"transport", driver.AppSendReceipt{}, errors.New("transport"), ErrSendUncertain, true},
		{"session stopped", driver.AppSendReceipt{}, driver.ErrSessionStopped, driver.ErrSessionStopped, false},
		{"service rejection", driver.AppSendReceipt{}, &driver.ServiceRejected{Service: "sendapp", Code: 5}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{appResult: c.result, appErr: c.err}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			_, err = p.MessageSendURL("alice", shareTestPayload())
			if err == nil {
				t.Fatal("send accepted")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if errors.Is(err, ErrSendUncertain) != c.uncertain {
				t.Fatalf("uncertain = %t, error = %v", c.uncertain, err)
			}
			if c.name == "rejected" || c.name == "service rejection" {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Service != "sendapp" {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.appCalls != 1 {
				t.Fatalf("app calls = %d", runtime.appCalls)
			}
			if len(p.store.list()) != 0 {
				t.Fatal("failed send was stored")
			}
		})
	}
}
