package puppetlinux

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func TestContactCardID(t *testing.T) {
	content := `<msg username="shared_user" nickname="Shared &amp; contact" unknown="kept"/>`
	username, err := contactCardID(cardMessage(42, content))
	if err != nil || username != "shared_user" {
		t.Fatalf("username = %q, %v", username, err)
	}
	if username, err := contactCardID(cardMessage(42, `<msg username="shared_user"/>`)); err != nil || username != "shared_user" {
		t.Fatalf("minimal username = %q, %v", username, err)
	}
}

func TestMessageContactFromProfileAndSync(t *testing.T) {
	content := `<msg username="shared_user" nickname="Shared"/>`
	profile := newFakeProfile()
	profile.message.Type = 42
	profile.message.LocalType = "42"
	profile.message.Content = model.DecodedField{Text: &content, State: model.DecodeUTF8}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	username, err := p.MessageContact(profile.message.ID.String())
	if err != nil || username != "shared_user" {
		t.Fatalf("profile contact = %q, %v", username, err)
	}

	p, err = newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.handleSyncMessage(driver.SyncMessage{
		Peer:      "alice",
		Type:      42,
		Text:      &content,
		CreatedAt: time.Unix(1700000000, 0),
		DedupeKey: "server:alice:42",
	})
	username, err = p.MessageContact(p.store.list()[0].ID.String())
	if err != nil || username != "shared_user" {
		t.Fatalf("sync contact = %q, %v", username, err)
	}
}

func TestContactCardIDRejectsInvalidForms(t *testing.T) {
	cases := []struct {
		name    string
		message model.Message
		want    error
	}{
		{"non-contact type", cardMessage(1, `<msg username="user"/>`), ErrUnsupported},
		{"missing username", cardMessage(42, `<msg nickname="Nick"/>`), ErrUnsupported},
		{"whitespace username", cardMessage(42, `<msg username="two words"/>`), ErrUnsupported},
		{"long username", cardMessage(42, `<msg username="`+strings.Repeat("a", maxContactIDBytes+1)+`"/>`), ErrUnsupported},
		{"control nickname", cardMessage(42, `<msg username="user" nickname="bad&#10;line"/>`), ErrUnsupported},
		{"child element", cardMessage(42, `<msg username="user"><appmsg/></msg>`), ErrUnsupported},
		{"stray text", cardMessage(42, `<msg username="user">junk</msg>`), ErrUnsupported},
		{"namespaced attribute", cardMessage(42, `<msg username="user" xmlns:x="u" x:role="a"/>`), ErrUnsupported},
		{"doctype", cardMessage(42, `<!DOCTYPE msg><msg username="user"/>`), model.ErrInvalidMetadata},
		{"malformed", cardMessage(42, `<msg username="user"`), model.ErrInvalidMetadata},
		{"oversized", cardMessage(42, strings.Repeat(" ", maxContactContentBytes+1)), model.ErrResourceLimit},
		{"missing content", model.Message{Type: 42, LocalType: "42"}, model.ErrInvalidMetadata},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := contactCardID(c.message); !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
		})
	}
}
