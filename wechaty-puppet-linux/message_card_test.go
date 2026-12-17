package puppetlinux

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func cardMessage(messageType int64, content string) model.Message {
	text := content
	return model.Message{
		ID: model.MessageID{
			Database: "message/message_0.db",
			Table:    "Msg_00000000000000000000000000000001",
			LocalID:  "1",
		},
		Type:      messageType,
		LocalType: strconv.FormatInt(messageType, 10),
		Content:   model.DecodedField{Text: &text, State: model.DecodeUTF8},
	}
}

func stringPointer(value string) *string { return &value }

func TestLinkCardPayload(t *testing.T) {
	content := `<msg><appmsg><type>5</type><title>Example &amp; Title</title>` +
		`<des>Description</des><url>https://example.invalid/page</url>` +
		`<sourcedisplayname>Example</sourcedisplayname>` +
		`<thumburl>https://example.invalid/thumb.jpg</thumburl></appmsg></msg>`
	payload, err := linkCardPayload(cardMessage(49, content))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Title != "Example & Title" || payload.Description != "Description" ||
		payload.Url != "https://example.invalid/page" ||
		payload.ThumbnailUrl != "https://example.invalid/thumb.jpg" {
		t.Fatalf("payload = %+v", payload)
	}

	group := cardMessage(49, "alice:\n"+content)
	group.Peer = stringPointer("room@chatroom")
	group.Sender = stringPointer("alice")
	groupPayload, err := linkCardPayload(group)
	if err != nil || groupPayload.Title != "Example & Title" {
		t.Fatalf("group payload = %+v, %v", groupPayload, err)
	}
}

func TestLinkCardPayloadStoredSubtype(t *testing.T) {
	content := `<msg><appmsg><type>5</type><title>Title</title></appmsg></msg>`
	matching := cardMessage(49, content)
	matching.LocalType = strconv.FormatUint(5<<32, 10)
	if _, err := linkCardPayload(matching); err != nil {
		t.Fatalf("matching stored subtype: %v", err)
	}
	for name, localType := range map[string]string{
		"mismatch": strconv.FormatUint(6<<32, 10),
		"invalid":  "not-a-number",
	} {
		message := cardMessage(49, content)
		message.LocalType = localType
		if _, err := linkCardPayload(message); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s stored subtype error = %v", name, err)
		}
	}
}

func TestLinkCardPayloadFiltersURLs(t *testing.T) {
	content := `<msg><appmsg><type>5</type><title>Title</title>` +
		`<url>javascript:alert(1)</url><thumburl>http://127.0.0.1/thumb.jpg</thumburl></appmsg></msg>`
	payload, err := linkCardPayload(cardMessage(49, content))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Url != "" || payload.ThumbnailUrl != "" || payload.Title != "Title" {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestSharedLinkURLs(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://example.invalid/x":          true,
		"https://example.invalid:443/x":      true,
		"http://example.invalid:80/x":        true,
		"http://@example.invalid/x":          true,
		"http://user@example.invalid/x":      false,
		"http://user:pass@example.invalid/x": false,
		"http://:8080/x":                     false,
		"https://example.invalid:8443/x":     true,
		"javascript:alert(1)":                false,
		"https://example.invalid/x#fragment": true,
		"http://127.0.0.1/thumb.jpg":         true,
	} {
		if got := validSharedLinkURL(raw); got != want {
			t.Fatalf("validSharedLinkURL(%q) = %t, want %t", raw, got, want)
		}
	}
	for raw, want := range map[string]bool{
		"https://example.invalid/thumb.jpg":      true,
		"https://example.invalid:443/thumb.jpg":  true,
		"https://example.invalid:8443/thumb.jpg": false,
		"https://example.invalid/thumb.jpg#x":    false,
		"http://127.0.0.1/thumb.jpg":             false,
		"http://[::1]/thumb.jpg":                 false,
		"http://[::ffff:8.8.8.8]/thumb.jpg":      false,
		"http://0.0.0.0/thumb.jpg":               false,
		"http://240.0.0.1/thumb.jpg":             false,
		"http://100.64.0.1/thumb.jpg":            false,
		"https://[2001:db8::1]/thumb.jpg":        false,
	} {
		if got := validThumbnailURL(raw); got != want {
			t.Fatalf("validThumbnailURL(%q) = %t, want %t", raw, got, want)
		}
	}
}

func TestLinkCardPayloadRejectsUnsupported(t *testing.T) {
	cases := map[string]model.Message{
		"non-link type": cardMessage(1, `<msg><appmsg><type>5</type><title>T</title></appmsg></msg>`),
		"channels":      cardMessage(49, `<msg><appmsg><type>51</type><title>T</title></appmsg></msg>`),
		"missing app":   cardMessage(49, `<msg></msg>`),
		"empty card":    cardMessage(49, `<msg><appmsg><type>5</type></appmsg></msg>`),
		"namespaced app": cardMessage(49,
			`<msg><x:appmsg xmlns:x="u"><type>5</type><title>T</title></x:appmsg></msg>`),
		"duplicate app": cardMessage(49,
			`<msg><appmsg><type>5</type><title>A</title></appmsg><appmsg xmlns="u"><type>5</type><title>B</title></appmsg></msg>`),
		"duplicate field": cardMessage(49,
			`<msg><appmsg><type>5</type><title>A</title><title>B</title></appmsg></msg>`),
	}
	for name, message := range cases {
		if _, err := linkCardPayload(message); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
}

func TestLinkCardPayloadIgnoresUnrelatedNamespaces(t *testing.T) {
	content := `<msg><appmsg><type>5</type><title>T</title>` +
		`<foo:bar xmlns:foo="u"/></appmsg></msg>`
	payload, err := linkCardPayload(cardMessage(49, content))
	if err != nil || payload.Title != "T" {
		t.Fatalf("payload = %+v, %v", payload, err)
	}

	namespaced := `<msg><appmsg><type>5</type><title xmlns="u">T</title>` +
		`<url>https://example.invalid/</url></appmsg></msg>`
	payload, err = linkCardPayload(cardMessage(49, namespaced))
	if err != nil || payload.Title != "" || payload.Url != "https://example.invalid/" {
		t.Fatalf("namespaced field payload = %+v, %v", payload, err)
	}
}

func TestLinkCardPayloadRejectsMalformed(t *testing.T) {
	cases := map[string]model.Message{
		"doctype":       cardMessage(49, `<!DOCTYPE msg><msg><appmsg><type>5</type><title>T</title></appmsg></msg>`),
		"bad subtype":   cardMessage(49, `<msg><appmsg><type>nope</type><title>T</title></appmsg></msg>`),
		"missing text":  {Type: 49, LocalType: "49"},
		"junk document": cardMessage(49, `junk<msg/>`),
		"multiple roots": cardMessage(49, `<msg><appmsg><type>5</type><title>A</title></appmsg></msg>`+
			`<msg><appmsg><type>5</type><title>B</title></appmsg></msg>`),
		"too deep": cardMessage(49, `<msg><appmsg><type>5</type><title>T</title>`+
			strings.Repeat("<x>", maxCardDepth+1)+strings.Repeat("</x>", maxCardDepth+1)+`</appmsg></msg>`),
	}
	for name, message := range cases {
		if _, err := linkCardPayload(message); !errors.Is(err, model.ErrInvalidMetadata) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	oversized := cardMessage(49, strings.Repeat(" ", maxCardContentBytes+1))
	if _, err := linkCardPayload(oversized); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatalf("oversized error = %v", err)
	}
	manyNodes := cardMessage(49, `<msg><appmsg><type>5</type><title>T</title>`+
		strings.Repeat("<x/>", maxCardNodes)+`</appmsg></msg>`)
	if _, err := linkCardPayload(manyNodes); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatalf("node limit error = %v", err)
	}
}

func TestLocationCardPayload(t *testing.T) {
	content := `<msg><location x="39.995120999999997" y="116.3341"` +
		` poiname="Place" label="Address"/></msg>`
	payload, err := locationCardPayload(cardMessage(48, content))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Latitude != 39.995120999999997 || payload.Longitude != 116.3341 ||
		payload.Name != "Place" || payload.Address != "Address" {
		t.Fatalf("payload = %+v", payload)
	}

	group := cardMessage(48, "alice:\n"+content)
	group.Peer = stringPointer("room@im.chatroom")
	group.Sender = stringPointer("alice")
	groupPayload, err := locationCardPayload(group)
	if err != nil || groupPayload.Name != "Place" {
		t.Fatalf("group payload = %+v, %v", groupPayload, err)
	}

	unusedNamespace := `<msg><location x="1" y="2" xmlns:x="u"/></msg>`
	namespacePayload, err := locationCardPayload(cardMessage(48, unusedNamespace))
	if err != nil || namespacePayload.Latitude != 1 || namespacePayload.Longitude != 2 {
		t.Fatalf("unused namespace payload = %+v, %v", namespacePayload, err)
	}
}

func TestLocationCardPayloadRejectsInvalid(t *testing.T) {
	cases := map[string]model.Message{
		"non-location type":   cardMessage(49, `<msg><location x="1" y="2"/></msg>`),
		"missing coordinates": cardMessage(48, `<msg><location x="1"/></msg>`),
		"out of range":        cardMessage(48, `<msg><location x="91" y="2"/></msg>`),
		"child element":       cardMessage(48, `<msg><location x="1" y="2"><x/></location></msg>`),
		"control text":        cardMessage(48, `<msg><location x="1" y="2" label="bad&#10;line"/></msg>`),
		"missing pin":         cardMessage(48, `<msg></msg>`),
		"bad scale":           cardMessage(48, `<msg><location x="1" y="2" scale="1.5"/></msg>`),
		"bad maptype":         cardMessage(48, `<msg><location x="1" y="2" maptype="`+strings.Repeat("a", maxLocationIdentifier+1)+`"/></msg>`),
		"control poi":         cardMessage(48, `<msg><location x="1" y="2" poiid="bad&#10;id"/></msg>`),
		"namespaced attr":     cardMessage(48, `<msg><location x="1" y="2" xmlns:x="u" x:scale="1"/></msg>`),
		"duplicate pin":       cardMessage(48, `<msg><location x="1" y="2"/><location x="1" y="2"/></msg>`),
	}
	for name, message := range cases {
		_, err := locationCardPayload(message)
		if name == "non-location type" || name == "missing pin" || name == "duplicate pin" {
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%s error = %v", name, err)
			}
			continue
		}
		if !errors.Is(err, model.ErrInvalidMetadata) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
}

func TestMessageCardsFromProfile(t *testing.T) {
	profile := newFakeProfile()
	content := `<msg><appmsg><type>5</type><title>Title</title><url>https://example.invalid/</url></appmsg></msg>`
	profile.message.Type = 49
	profile.message.LocalType = "49"
	profile.message.Content = model.DecodedField{Text: &content, State: model.DecodeUTF8}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := p.MessageURL(profile.message.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if payload.Title != "Title" || payload.Url != "https://example.invalid/" {
		t.Fatalf("payload = %+v", payload)
	}
	if _, err := p.MessageLocation(profile.message.ID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("location error = %v", err)
	}

	location := `<msg><location x="1.5" y="2.5" poiname="Name"/></msg>`
	profile.message.Type = 48
	profile.message.LocalType = "48"
	profile.message.Content = model.DecodedField{Text: &location, State: model.DecodeUTF8}
	locationPayload, err := p.MessageLocation(profile.message.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if locationPayload.Latitude != 1.5 || locationPayload.Longitude != 2.5 || locationPayload.Name != "Name" {
		t.Fatalf("location payload = %+v", locationPayload)
	}

	profile.message.Type = 1
	profile.message.LocalType = "1"
	if _, err := p.MessageURL(profile.message.ID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("text URL error = %v", err)
	}
}

func TestMediaFileBoxExtensions(t *testing.T) {
	cases := map[string]string{
		"image/png":  ".png",
		"image/jpeg": ".jpg",
		"image/gif":  ".gif",
		"image/webp": ".webp",
	}
	for mediaType, extension := range cases {
		box, err := mediaFileBox(model.CachedBytes{MediaType: mediaType, Bytes: []byte{1}}, "image")
		if err != nil {
			t.Fatalf("%s: %v", mediaType, err)
		}
		if box.Name != "image"+extension {
			t.Fatalf("%s name = %q", mediaType, box.Name)
		}
	}
}

func TestMessageCardsFromStore(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	link := cardMessage(49, `<msg><appmsg><type>5</type><title>Stored</title></appmsg></msg>`)
	if !p.store.put(link, "") {
		t.Fatal("link was not stored")
	}
	payload, err := p.MessageURL(link.ID.String())
	if err != nil || payload.Title != "Stored" {
		t.Fatalf("stored link = %+v, %v", payload, err)
	}

	location := cardMessage(48, `<msg><location x="3" y="4" poiname="Stored"/></msg>`)
	location.ID.LocalID = "2"
	if !p.store.put(location, "") {
		t.Fatal("location was not stored")
	}
	locationPayload, err := p.MessageLocation(location.ID.String())
	if err != nil || locationPayload.Latitude != 3 || locationPayload.Longitude != 4 {
		t.Fatalf("stored location = %+v, %v", locationPayload, err)
	}
}

func TestMessageCardsWithoutProfile(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MessageURL("id"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("URL error = %v", err)
	}
	if _, err := p.MessageLocation("id"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("location error = %v", err)
	}
}
