package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"strings"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// RoomQRCodeResult holds the raw image bytes and/or invite URL returned by CGI 168.
type RoomQRCodeResult struct {
	Image []byte
	URL   string
}

// ContactLabel is one account contact label/tag returned by CGIs 635/639.
type ContactLabel struct {
	ID   uint32
	Name string
}

// SetRoomAnnouncement writes non-empty announcement text via CGI 993 without retry.
func (c *AccountClient) SetRoomAnnouncement(ctx context.Context, roomID, text string) (RoomMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomMutationResult{}, ErrAccountStopped
	}
	sourceID, err := randomHex32()
	if err != nil {
		return RoomMutationResult{}, err
	}
	dataID, err := randomHex32()
	if err != nil {
		return RoomMutationResult{}, err
	}
	request, err := wire.RoomSetAnnouncementRequest(&c.state.Device, c.state.UIN,
		c.state.OwnUsername, roomID, text, uint32(time.Now().Unix()), sourceID, dataID)
	if err != nil {
		return RoomMutationResult{}, err
	}
	reply, err := c.rpc(ctx, 993, "/cgi-bin/micromsg-bin/setchatroomannouncement", request)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeRoomClearAnnouncement(reply)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	return convertRoomMutation(result), nil
}

// RoomQRCode fetches a joined group's invite QR code via CGI 168 getqrcode.
func (c *AccountClient) RoomQRCode(ctx context.Context, roomID string) (RoomQRCodeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomQRCodeResult{}, ErrAccountStopped
	}
	request, err := wire.RoomQRCodeRequest(&c.state.Device, c.state.UIN, roomID)
	if err != nil {
		return RoomQRCodeResult{}, err
	}
	reply, err := c.rpc(ctx, 168, "/cgi-bin/micromsg-bin/getqrcode", request)
	if err != nil {
		return RoomQRCodeResult{}, translateAccountError(err)
	}
	qr, err := wire.DecodeRoomQRCode(reply)
	if err != nil {
		return RoomQRCodeResult{}, translateAccountError(err)
	}
	return RoomQRCodeResult{
		Image: append([]byte(nil), qr.Image...),
		URL:   qr.URL,
	}, nil
}

// SendContactCard fetches a fresh ModContact via CGI 182 and submits a type-42
// contact card via CGI 522 newsendmsg without retry.
func (c *AccountClient) SendContactCard(ctx context.Context, destination, contactID string, opts SendTextOptions) (TextSendResult, string, error) {
	if opts.IdempotencyKey == "" {
		return TextSendResult{}, "", errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	clientID := wire.ClientMessageID([]byte(opts.IdempotencyKey))

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return TextSendResult{}, "", ErrAccountStopped
	}
	lookupReq, err := wire.ContactLookupRequest(&c.state.Device, c.state.UIN, contactID)
	if err != nil {
		return TextSendResult{}, "", err
	}
	lookupReply, err := c.rpc(ctx, 182, "/cgi-bin/micromsg-bin/getcontact", lookupReq)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	record, err := wire.DecodeContactLookup(lookupReply, contactID)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	profile, err := wire.DecodeContactCardProfile(record.Raw)
	if err != nil {
		return TextSendResult{}, "", err
	}
	cardXML, err := wire.ContactCardXML(profile)
	if err != nil {
		return TextSendResult{}, "", err
	}
	sendReq, err := wire.TypedSendRequest(destination, cardXML, 42, createdAt, clientID, opts.Source)
	if err != nil {
		return TextSendResult{}, "", err
	}
	reply, err := c.rpc(ctx, 522, "/cgi-bin/micromsg-bin/newsendmsg", sendReq)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	result, err := wire.DecodeTextSend(reply, destination, clientID)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	return convertTextSendResult(result), cardXML, nil
}

// SendLocation submits a type-48 static location pin via CGI 522 newsendmsg without retry.
func (c *AccountClient) SendLocation(ctx context.Context, destination string, lat, lng float64, name, address string, scale int32, opts SendTextOptions) (TextSendResult, string, error) {
	if opts.IdempotencyKey == "" {
		return TextSendResult{}, "", errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	clientID := wire.ClientMessageID([]byte(opts.IdempotencyKey))
	locXML, err := wire.LocationXML(lat, lng, name, address, scale)
	if err != nil {
		return TextSendResult{}, "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return TextSendResult{}, "", ErrAccountStopped
	}
	sendReq, err := wire.TypedSendRequest(destination, locXML, 48, createdAt, clientID, opts.Source)
	if err != nil {
		return TextSendResult{}, "", err
	}
	reply, err := c.rpc(ctx, 522, "/cgi-bin/micromsg-bin/newsendmsg", sendReq)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	result, err := wire.DecodeTextSend(reply, destination, clientID)
	if err != nil {
		return TextSendResult{}, "", translateAccountError(err)
	}
	return convertTextSendResult(result), locXML, nil
}

// ForwardAppMessage extracts the <appmsg> subtree from rawXML, appends
// <fromusername>, and submits it via CGI 222 sendappmsg without retry.
func (c *AccountClient) ForwardAppMessage(ctx context.Context, destination, rawXML string, opts SendAppOptions) (AppSendResult, string, error) {
	if opts.IdempotencyKey == "" {
		return AppSendResult{}, "", errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return AppSendResult{}, "", ErrAccountStopped
	}
	subtype, wireXML, md5Hex, err := extractForwardAppMsg(c.state.OwnUsername, rawXML)
	if err != nil {
		return AppSendResult{}, "", err
	}
	req, err := wire.AppMsgForwardRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		destination, wireXML, opts.IdempotencyKey, createdAt, subtype, md5Hex, nil, 2)
	if err != nil {
		return AppSendResult{}, "", err
	}
	reply, err := c.rpc(ctx, 222, "/cgi-bin/micromsg-bin/sendappmsg", req)
	if err != nil {
		return AppSendResult{}, "", translateAccountError(err)
	}
	result, err := wire.DecodeAppSend(reply, opts.IdempotencyKey)
	if err != nil {
		return AppSendResult{}, "", translateAccountError(err)
	}
	return convertAppSendResult(result), "<msg>" + wireXML + "</msg>", nil
}

// ListContactLabels lists all account contact labels via CGI 639.
func (c *AccountClient) ListContactLabels(ctx context.Context) ([]ContactLabel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil, ErrAccountStopped
	}
	req, err := wire.ContactLabelListRequest(&c.state.Device, c.state.UIN)
	if err != nil {
		return nil, err
	}
	reply, err := c.rpc(ctx, 639, "/cgi-bin/micromsg-bin/getcontactlabellist", req)
	if err != nil {
		return nil, translateAccountError(err)
	}
	labels, err := wire.DecodeContactLabelList(reply)
	if err != nil {
		return nil, translateAccountError(err)
	}
	out := make([]ContactLabel, 0, len(labels))
	for _, l := range labels {
		out = append(out, ContactLabel{ID: l.ID, Name: l.Name})
	}
	return out, nil
}

// ContactLabelIDs fetches a contact's current label IDs from ModContact field 61 via CGI 182.
func (c *AccountClient) ContactLabelIDs(ctx context.Context, contactID string) ([]uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil, ErrAccountStopped
	}
	req, err := wire.ContactLookupRequest(&c.state.Device, c.state.UIN, contactID)
	if err != nil {
		return nil, err
	}
	reply, err := c.rpc(ctx, 182, "/cgi-bin/micromsg-bin/getcontact", req)
	if err != nil {
		return nil, translateAccountError(err)
	}
	record, err := wire.DecodeContactLookup(reply, contactID)
	if err != nil {
		return nil, translateAccountError(err)
	}
	return wire.ContactLabelIDsFromModContact(record.Raw)
}

// AddContactLabels creates one or more contact labels via CGI 635.
func (c *AccountClient) AddContactLabels(ctx context.Context, names []string) ([]ContactLabel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil, ErrAccountStopped
	}
	req, err := wire.AddContactLabelsRequest(&c.state.Device, c.state.UIN, names)
	if err != nil {
		return nil, err
	}
	reply, err := c.rpc(ctx, 635, "/cgi-bin/micromsg-bin/addcontactlabel", req)
	if err != nil {
		return nil, translateAccountError(err)
	}
	labels, err := wire.DecodeContactLabelList(reply)
	if err != nil {
		return nil, translateAccountError(err)
	}
	out := make([]ContactLabel, 0, len(labels))
	for _, l := range labels {
		out = append(out, ContactLabel{ID: l.ID, Name: l.Name})
	}
	return out, nil
}

// DeleteContactLabels deletes contact labels by ID via CGI 636.
func (c *AccountClient) DeleteContactLabels(ctx context.Context, ids []uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ErrAccountStopped
	}
	req, err := wire.DeleteContactLabelsRequest(&c.state.Device, c.state.UIN, ids)
	if err != nil {
		return err
	}
	reply, err := c.rpc(ctx, 636, "/cgi-bin/micromsg-bin/delcontactlabel", req)
	if err != nil {
		return translateAccountError(err)
	}
	return translateAccountError(wire.DecodeContactLabelAck(reply))
}

// SetContactLabels replaces one contact's label ID set via CGI 638.
func (c *AccountClient) SetContactLabels(ctx context.Context, contactID string, labelIDs []uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ErrAccountStopped
	}
	req, err := wire.ModifyContactLabelsRequest(&c.state.Device, c.state.UIN, []wire.ContactLabelAssignment{
		{Username: contactID, LabelIDs: labelIDs},
	})
	if err != nil {
		return err
	}
	reply, err := c.rpc(ctx, 638, "/cgi-bin/micromsg-bin/modifycontactlabellist", req)
	if err != nil {
		return translateAccountError(err)
	}
	return translateAccountError(wire.DecodeContactLabelAck(reply))
}

func randomHex32() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func extractForwardAppMsg(sender, rawXML string) (uint32, string, string, error) {
	trimmed := strings.TrimSpace(rawXML)
	if idx := strings.Index(trimmed, "<appmsg"); idx >= 0 {
		end := strings.LastIndex(trimmed, "</appmsg>")
		if end <= idx {
			return 0, "", "", errors.New("invalid appmsg xml")
		}
		trimmed = trimmed[idx : end+len("</appmsg>")]
	} else {
		return 0, "", "", errors.New("missing appmsg element")
	}
	var parsed struct {
		Type           uint32 `xml:"type"`
		MD5            string `xml:"md5"`
		DisableForward string `xml:"disableforward"`
	}
	if err := xml.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return 0, "", "", errors.New("invalid appmsg xml")
	}
	if parsed.Type == 0 {
		return 0, "", "", errors.New("missing appmsg subtype")
	}
	if strings.TrimSpace(parsed.DisableForward) == "1" {
		return 0, "", "", errors.New("forwarding disabled by message")
	}
	escSender := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;").Replace(sender)
	wireXML := trimmed + "<fromusername>" + escSender + "</fromusername>"
	return parsed.Type, wireXML, strings.TrimSpace(parsed.MD5), nil
}
