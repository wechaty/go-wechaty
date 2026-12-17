package puppetlinux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/tuotoo/qrcode"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

func (p *PuppetLinux) extendedSession() (driver.ExtendedSession, time.Duration, error) {
	session, timeout, err := p.sendSession()
	if err != nil {
		return nil, 0, err
	}
	ext, ok := session.(driver.ExtendedSession)
	if !ok {
		return nil, 0, ErrUnsupported
	}
	return ext, timeout, nil
}

// RoomQRCode fetches a joined group's invite QR code URL via CGI 168. When the
// server returns only a QR PNG image, it decodes the embedded QR URL locally.
func (p *PuppetLinux) RoomQRCode(roomID string) (string, error) {
	ext, timeout, err := p.extendedSession()
	if err != nil {
		return "", err
	}
	if !isChatroom(roomID) {
		return "", errors.New("wechaty-puppet-linux: invalid room ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	qr, err := ext.RoomQRCode(ctx, roomID)
	if err != nil {
		return "", err
	}
	if qr.URL != "" {
		return qr.URL, nil
	}
	if len(qr.Image) > 0 {
		matrix, err := qrcode.Decode(bytes.NewReader(qr.Image))
		if err == nil && matrix != nil && matrix.Content != "" {
			return matrix.Content, nil
		}
	}
	return "", errors.New("wechaty-puppet-linux: room QR code unavailable")
}

// MessageSendContact sends a personal/official contact card (type 42) via CGI 522.
func (p *PuppetLinux) MessageSendContact(conversationID, contactID string) (string, error) {
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", err
	}
	ext, ok := session.(driver.ExtendedSession)
	if !ok {
		return "", ErrUnsupported
	}
	if !validDestination(conversationID, 256) || !validDestination(contactID, 256) {
		return "", errors.New("wechaty-puppet-linux: invalid contact card destination or contact ID")
	}
	key, err := newIdempotencyKey()
	if err != nil {
		return "", err
	}
	createdAt := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	receipt, cardXML, err := ext.SendContactCard(ctx, conversationID, contactID, driver.SendOptions{
		IdempotencyKey: key,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapTypedSendError(err)
	}
	if !receipt.Accepted {
		code := receipt.OuterCode
		if receipt.ItemCode != nil && *receipt.ItemCode != 0 {
			code = *receipt.ItemCode
		}
		return "", &driver.ServiceRejected{Service: "newsendmsg", Code: code}
	}
	if receipt.ServerMessageID == nil || !receipt.ReturnedDestinationMatches || !receipt.ReturnedClientIDMatches {
		return "", ErrSendUncertain
	}
	return p.storeOutgoing(conversationID, session.OwnUsername(), createdAt, 42, "42", cardXML, receipt.ServerMessageID), nil
}

// MessageSendLocation sends a static location pin (type 48) via CGI 522.
func (p *PuppetLinux) MessageSendLocation(conversationID string, payload *schemas.LocationPayload) (string, error) {
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", err
	}
	ext, ok := session.(driver.ExtendedSession)
	if !ok {
		return "", ErrUnsupported
	}
	if !validDestination(conversationID, 256) || payload == nil {
		return "", errors.New("wechaty-puppet-linux: invalid location payload")
	}
	if math.IsNaN(payload.Latitude) || math.IsInf(payload.Latitude, 0) || payload.Latitude < -90 || payload.Latitude > 90 ||
		math.IsNaN(payload.Longitude) || math.IsInf(payload.Longitude, 0) || payload.Longitude < -180 || payload.Longitude > 180 {
		return "", errors.New("wechaty-puppet-linux: invalid location coordinates")
	}
	key, err := newIdempotencyKey()
	if err != nil {
		return "", err
	}
	createdAt := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	receipt, locXML, err := ext.SendLocation(ctx, conversationID, driver.LocationInput{
		Latitude:  payload.Latitude,
		Longitude: payload.Longitude,
		Name:      payload.Name,
		Address:   payload.Address,
		Scale:     15,
	}, driver.SendOptions{
		IdempotencyKey: key,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapTypedSendError(err)
	}
	if !receipt.Accepted {
		code := receipt.OuterCode
		if receipt.ItemCode != nil && *receipt.ItemCode != 0 {
			code = *receipt.ItemCode
		}
		return "", &driver.ServiceRejected{Service: "newsendmsg", Code: code}
	}
	if receipt.ServerMessageID == nil || !receipt.ReturnedDestinationMatches || !receipt.ReturnedClientIDMatches {
		return "", ErrSendUncertain
	}
	return p.storeOutgoing(conversationID, session.OwnUsername(), createdAt, 48, "48", locXML, receipt.ServerMessageID), nil
}

func mapTypedSendError(err error) error {
	if errors.Is(err, driver.ErrSessionStopped) {
		return err
	}
	var rejected *driver.ServiceRejected
	if errors.As(err, &rejected) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrSendUncertain, err)
}

// TagContactList lists all account tag names (when contactID == "") or the tag
// names assigned to contactID (via CGI 639 + CGI 182 ModContact field 61).
func (p *PuppetLinux) TagContactList(contactID string) ([]string, error) {
	ext, timeout, err := p.extendedSession()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	labels, err := ext.ListContactLabels(ctx)
	if err != nil {
		return nil, err
	}
	if contactID == "" {
		names := make([]string, 0, len(labels))
		for _, l := range labels {
			names = append(names, l.Name)
		}
		return names, nil
	}
	ids, err := ext.ContactLabelIDs(ctx, contactID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uint32]string, len(labels))
	for _, l := range labels {
		byID[l.ID] = l.Name
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if name, ok := byID[id]; ok {
			names = append(names, name)
		}
	}
	return names, nil
}

// TagContactAdd assigns tagName to contactID, creating the label via CGI 635 if
// it does not yet exist, then updating the contact's label set via CGI 638.
func (p *PuppetLinux) TagContactAdd(tagName, contactID string) error {
	if strings.TrimSpace(tagName) == "" || contactID == "" {
		return errors.New("wechaty-puppet-linux: empty tag name or contact ID")
	}
	ext, timeout, err := p.extendedSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	labels, err := ext.ListContactLabels(ctx)
	if err != nil {
		return err
	}
	var targetID uint32
	for _, l := range labels {
		if l.Name == tagName {
			targetID = l.ID
			break
		}
	}
	if targetID == 0 {
		created, err := ext.AddContactLabel(ctx, tagName)
		if err != nil {
			return err
		}
		targetID = created.ID
	}
	current, err := ext.ContactLabelIDs(ctx, contactID)
	if err != nil {
		return err
	}
	for _, id := range current {
		if id == targetID {
			return nil
		}
	}
	next := append(append([]uint32(nil), current...), targetID)
	if err := ext.SetContactLabels(ctx, contactID, next); err != nil {
		return err
	}
	_ = p.DirtyPayload(schemas.PayloadTypeContact, contactID)
	return nil
}

// TagContactRemove removes tagName from contactID via CGI 638.
func (p *PuppetLinux) TagContactRemove(tagName, contactID string) error {
	if strings.TrimSpace(tagName) == "" || contactID == "" {
		return errors.New("wechaty-puppet-linux: empty tag name or contact ID")
	}
	ext, timeout, err := p.extendedSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	labels, err := ext.ListContactLabels(ctx)
	if err != nil {
		return err
	}
	var targetID uint32
	for _, l := range labels {
		if l.Name == tagName {
			targetID = l.ID
			break
		}
	}
	if targetID == 0 {
		return nil
	}
	current, err := ext.ContactLabelIDs(ctx, contactID)
	if err != nil {
		return err
	}
	next := make([]uint32, 0, len(current))
	removed := false
	for _, id := range current {
		if id == targetID {
			removed = true
			continue
		}
		next = append(next, id)
	}
	if !removed {
		return nil
	}
	if err := ext.SetContactLabels(ctx, contactID, next); err != nil {
		return err
	}
	_ = p.DirtyPayload(schemas.PayloadTypeContact, contactID)
	return nil
}

// TagContactDelete deletes an account contact label by name via CGI 636.
func (p *PuppetLinux) TagContactDelete(tagName string) error {
	if strings.TrimSpace(tagName) == "" {
		return errors.New("wechaty-puppet-linux: empty tag name")
	}
	ext, timeout, err := p.extendedSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	labels, err := ext.ListContactLabels(ctx)
	if err != nil {
		return err
	}
	for _, l := range labels {
		if l.Name == tagName {
			return ext.DeleteContactLabel(ctx, l.ID)
		}
	}
	return ErrNotFound
}

// parseReferMessage parses an incoming Type 49 subtype 57 quote/reply message
// into (replyTitle, *schemas.ReferMessagePayload, ok).
func parseReferMessage(rawXML string) (string, *schemas.ReferMessagePayload, bool) {
	ref, ok := msgxml.ParseReferMessage(rawXML)
	if !ok {
		return "", nil, false
	}
	return ref.ReplyTitle, &schemas.ReferMessagePayload{
		Type:        mapMessageType(ref.RawType),
		SourceMsgID: ref.SourceMsgID,
		TalkerId:    ref.TalkerID,
		RoomId:      ref.RoomID,
		DisplayName: ref.DisplayName,
		Content:     ref.Content,
		Timestamp:   ref.Timestamp,
	}, true
}
