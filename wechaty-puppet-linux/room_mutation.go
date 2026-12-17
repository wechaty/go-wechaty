package puppetlinux

import (
	"context"
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

// RoomCreate creates a group with the supplied non-self contacts.
func (p *PuppetLinux) RoomCreate(contactIDList []string, topic string) (string, error) {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return "", err
	}
	defer cancel()
	result, err := session.CreateRoom(ctx, append([]string(nil), contactIDList...), topic)
	if err != nil {
		return "", roomMutationError(err)
	}
	if result.Uncertain {
		return "", ErrRoomMutationUncertain
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "createchatroom", Code: result.ServiceCode}
	}
	if result.RoomID == "" {
		return "", ErrRoomMutationUncertain
	}
	members := append([]string(nil), contactIDList...)
	members = append(members, p.SelfID())
	p.overlay.recordCreated(result.RoomID, topic, members)
	p.observed.touchRoom(result.RoomID, topic, members...)
	for _, member := range members {
		p.observed.touchContact(member, "")
	}
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, result.RoomID)
	return result.RoomID, nil
}

// RoomAdd adds one non-self contact to a group without retry.
func (p *PuppetLinux) RoomAdd(roomID, contactID string) error {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return err
	}
	defer cancel()
	result, err := session.AddRoomMembers(ctx, roomID, []string{contactID})
	if err != nil {
		return roomMutationError(err)
	}
	if err := roomMutationOutcome(result, "addchatroommember"); err != nil {
		return err
	}
	p.overlay.recordMembers(roomID, []string{contactID}, true)
	p.observed.touchContact(contactID, "")
	p.observed.touchRoom(roomID, "", contactID)
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, roomID)
	_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, roomID)
	return nil
}

// RoomDel removes one non-self contact from a group without retry.
func (p *PuppetLinux) RoomDel(roomID, contactID string) error {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return err
	}
	defer cancel()
	result, err := session.RemoveRoomMembers(ctx, roomID, []string{contactID})
	if err != nil {
		return roomMutationError(err)
	}
	if err := roomMutationOutcome(result, "delchatroommember"); err != nil {
		return err
	}
	p.overlay.recordMembers(roomID, []string{contactID}, false)
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, roomID)
	_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, roomID)
	return nil
}

// SetRoomTopic renames a group without retry.
func (p *PuppetLinux) SetRoomTopic(roomID, topic string) error {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return err
	}
	defer cancel()
	result, err := session.RenameRoom(ctx, roomID, topic)
	if err != nil {
		return roomMutationError(err)
	}
	if err := roomMutationOutcome(result, "oplog"); err != nil {
		return err
	}
	p.overlay.recordTopic(roomID, topic)
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, roomID)
	return nil
}

// SetRoomAnnounce writes or clears a group announcement via CGI 993 without retry.
func (p *PuppetLinux) SetRoomAnnounce(roomID, text string) error {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return err
	}
	defer cancel()
	var result driver.RoomMutationReceipt
	if text == "" {
		result, err = session.ClearRoomAnnouncement(ctx, roomID)
	} else {
		ext, ok := session.(driver.ExtendedSession)
		if !ok {
			return ErrUnsupported
		}
		result, err = ext.SetRoomAnnouncement(ctx, roomID, text)
	}
	if err != nil {
		return roomMutationError(err)
	}
	if err := roomMutationOutcome(result, "setchatroomannouncement"); err != nil {
		return err
	}
	p.overlay.recordAnnouncement(roomID, text)
	if p.inventory != nil {
		p.inventory.applyGroupDetail(driver.GroupDetail{GroupID: roomID, Announcement: text})
	}
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, roomID)
	return nil
}

// RoomQuit submits the ordered group quit sequence without retry.
func (p *PuppetLinux) RoomQuit(roomID string) error {
	session, ctx, cancel, err := p.roomMutationContext()
	if err != nil {
		return err
	}
	defer cancel()
	result, err := session.LeaveRoom(ctx, roomID)
	if err != nil {
		return roomMutationError(err)
	}
	if err := roomMutationOutcome(result, "oplog"); err != nil {
		return err
	}
	p.overlay.recordRemoved(roomID)
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, roomID)
	_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, roomID)
	return nil
}

func (p *PuppetLinux) roomMutationContext() (driver.AccountSession, context.Context, context.CancelFunc, error) {
	session, timeout, err := p.sendSession()
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return session, ctx, cancel, nil
}

func roomMutationOutcome(result driver.RoomMutationReceipt, service string) error {
	if result.Uncertain {
		return ErrRoomMutationUncertain
	}
	if !result.Accepted {
		return &driver.ServiceRejected{Service: service, Code: result.ServiceCode}
	}
	return nil
}

func roomMutationError(err error) error {
	if errors.Is(err, driver.ErrSessionStopped) {
		return err
	}
	var rejected *driver.ServiceRejected
	if errors.As(err, &rejected) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrRoomMutationUncertain, err)
}
