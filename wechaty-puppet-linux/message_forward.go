package puppetlinux

import (
	"context"
	"errors"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

// MessageForward forwards an existing message to conversationID without
// delegating back into go-wechaty's recursive base method.
func (p *PuppetLinux) MessageForward(conversationID, messageID string) (string, error) {
	if conversationID == "" || messageID == "" {
		return "", errors.New("wechaty-puppet-linux: empty forward conversation or message ID")
	}
	if id, ok, err := p.tryForwardNativeAppMsg(conversationID, messageID); ok {
		return id, err
	}
	payload, err := p.MessagePayload(messageID)
	if err != nil {
		return "", err
	}
	switch payload.Type {
	case schemas.MessageTypeText:
		return p.MessageSendText(conversationID, payload.Text)
	case schemas.MessageTypeURL:
		urlPayload, err := p.MessageURL(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendURL(conversationID, urlPayload)
	case schemas.MessageTypeImage:
		box, err := p.forwardImageBox(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendFile(conversationID, box)
	case schemas.MessageTypeAttachment, schemas.MessageTypeVideo, schemas.MessageTypeAudio:
		box, err := p.MessageFile(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendFile(conversationID, box)
	case schemas.MessageTypeContact:
		contactID, err := p.MessageContact(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendContact(conversationID, contactID)
	case schemas.MessageTypeLocation:
		loc, err := p.MessageLocation(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendLocation(conversationID, loc)
	case schemas.MessageTypeMiniProgram:
		mp, err := p.MessageMiniProgram(messageID)
		if err != nil {
			return "", err
		}
		return p.MessageSendMiniProgram(conversationID, mp)
	default:
		return "", ErrUnsupported
	}
}

func (p *PuppetLinux) tryForwardNativeAppMsg(conversationID, messageID string) (string, bool, error) {
	msg, ok := p.lookupStoredMessage(messageID)
	if !ok || msg.Type != 49 {
		return "", false, nil
	}
	rawXML := p.messageMediaXML(messageID, msg)
	if rawXML == "" {
		return "", false, nil
	}
	// Do not natively forward subtype 57 quote messages as raw quotes; forward their text instead.
	if _, _, isRefer := parseReferMessage(rawXML); isRefer {
		return "", false, nil
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", false, nil
	}
	ext, ok := session.(driver.ExtendedSession)
	if !ok {
		return "", false, nil
	}
	key, err := newIdempotencyKey()
	if err != nil {
		return "", true, err
	}
	createdAt := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	receipt, storedXML, err := ext.ForwardAppMessage(ctx, conversationID, rawXML, driver.SendOptions{
		IdempotencyKey: key,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", true, mapTypedSendError(err)
	}
	if !receipt.Accepted {
		return "", true, &driver.ServiceRejected{Service: "sendappmsg", Code: receipt.ServiceCode}
	}
	if receipt.ServerMessageID == nil || !receipt.ClientIDMatches {
		return "", true, ErrSendUncertain
	}
	return p.storeOutgoing(conversationID, session.OwnUsername(), createdAt, 49, "49", storedXML, receipt.ServerMessageID), true, nil
}

func (p *PuppetLinux) forwardImageBox(messageID string) (*filebox.FileBox, error) {
	if box, err := p.MessageImage(messageID, schemas.ImageTypeArtwork); err == nil {
		return box, nil
	}
	if box, err := p.MessageImage(messageID, schemas.ImageTypeHD); err == nil {
		return box, nil
	}
	return p.MessageFile(messageID)
}
