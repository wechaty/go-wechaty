package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const (
	shareMessagePrefix       = "<msg>"
	shareMessageSuffix       = "</msg>"
	maxShareDestinationBytes = 256
	maxShareSenderBytes      = 256
	maxShareTitleBytes       = 16384
	maxShareDescriptionBytes = 16384
	// Keep the local outbox wrapper within the card parser's bound so a sent
	// card remains readable through MessageURL.
	maxShareXMLBytes = maxCardContentBytes - len(shareMessagePrefix) - len(shareMessageSuffix)
)

// MessageSendURL submits one shared-link card through the authenticated native
// session. Only metadata is sent; the target page and thumbnail are never
// fetched.
func (p *PuppetLinux) MessageSendURL(conversationID string, payload *schemas.UrlLinkPayload) (string, error) {
	if !validShareDestination(conversationID) || !validSharePayload(payload) {
		return "", ErrInvalidShare
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", err
	}
	sender := session.OwnUsername()
	content, err := shareXML(sender, payload)
	if err != nil {
		return "", err
	}
	idempotencyKey, err := newIdempotencyKey()
	if err != nil {
		return "", err
	}
	createdAt := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := session.SendApp(ctx, conversationID, content, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
	})
	if err != nil {
		if errors.Is(err, driver.ErrSessionStopped) {
			return "", err
		}
		var rejected *driver.ServiceRejected
		if errors.As(err, &rejected) {
			return "", err
		}
		return "", fmt.Errorf("%w: %v", ErrSendUncertain, err)
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "sendapp", Code: result.ServiceCode}
	}
	if result.ServerMessageID == nil || !result.ClientIDMatches {
		return "", ErrSendUncertain
	}
	peer := conversationID
	outgoing := true
	senderCopy := sender
	storedContent := shareMessagePrefix + content + shareMessageSuffix
	seq := p.nextSyncSeq()
	message := model.Message{
		ID: model.MessageID{
			Database: "outbox",
			Table:    outboxTable(conversationID),
			LocalID:  strconv.FormatUint(seq, 10),
		},
		ServerID:   cloneString(result.ServerMessageID),
		Peer:       &peer,
		Sender:     &senderCopy,
		Outgoing:   &outgoing,
		Type:       49,
		LocalType:  "49",
		CreateTime: createdAt.Unix(),
		Content:    model.DecodedField{Text: &storedContent, State: model.DecodeUTF8},
	}
	p.observeMessageEntities(peer, sender, nil)
	if p.store != nil {
		p.store.put(message, "")
	}
	p.recordOutboxRecall(message.ID.String(), peer, *result.ServerMessageID, seq, createdAt)
	return message.ID.String(), nil
}

// shareXML renders the app-message content used by CGI 222. The caller supplies
// all metadata; this never fetches the target or thumbnail.
func shareXML(sender string, payload *schemas.UrlLinkPayload) (string, error) {
	if !validShareSender(sender) || !validSharePayload(payload) {
		return "", ErrInvalidShare
	}
	var builder strings.Builder
	builder.WriteString(`<appmsg appid="" sdkver="0">`)
	writeShareTag(&builder, "title", payload.Title)
	writeShareTag(&builder, "des", payload.Description)
	writeShareTag(&builder, "action", "view")
	writeShareTag(&builder, "type", "5")
	writeShareTag(&builder, "showtype", "0")
	writeShareTag(&builder, "url", payload.Url)
	writeShareTag(&builder, "lowurl", "")
	writeShareTag(&builder, "thumburl", payload.ThumbnailUrl)
	writeShareTag(&builder, "sourceusername", "")
	writeShareTag(&builder, "sourcedisplayname", "")
	builder.WriteString("</appmsg>")
	writeShareTag(&builder, "fromusername", sender)
	if builder.Len() > maxShareXMLBytes {
		return "", ErrInvalidShare
	}
	return builder.String(), nil
}

func validSharePayload(payload *schemas.UrlLinkPayload) bool {
	if payload == nil ||
		strings.TrimSpace(payload.Title) == "" ||
		!validShareText(payload.Title, maxShareTitleBytes, false) ||
		!validShareText(payload.Description, maxShareDescriptionBytes, true) ||
		!utf8.ValidString(payload.Url) ||
		!validSharedLinkURL(payload.Url) ||
		!utf8.ValidString(payload.ThumbnailUrl) {
		return false
	}
	return payload.ThumbnailUrl == "" || validThumbnailURL(payload.ThumbnailUrl)
}

func validShareDestination(value string) bool {
	return validDestination(value, maxShareDestinationBytes)
}

func validDestination(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func validShareSender(value string) bool {
	if value == "" || len(value) > maxShareSenderBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validShareText(value string, max int, empty bool) bool {
	if (!empty && value == "") || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

var shareXMLReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)

func writeShareTag(builder *strings.Builder, name, value string) {
	builder.WriteByte('<')
	builder.WriteString(name)
	builder.WriteByte('>')
	builder.WriteString(shareXMLReplacer.Replace(value))
	builder.WriteString("</")
	builder.WriteString(name)
	builder.WriteByte('>')
}
