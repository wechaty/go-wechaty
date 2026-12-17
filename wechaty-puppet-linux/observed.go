package puppetlinux

import (
	"math"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/cache"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

const maxOutboxRecalls = cache.DefaultOutboxRecalls

type observedContact struct {
	id   string
	name string
}

type observedRegistry struct {
	inner *cache.Observed
}

func newObservedRegistry() *observedRegistry {
	return &observedRegistry{inner: cache.NewObserved()}
}

func (r *observedRegistry) clear() {
	if r != nil {
		r.inner.Clear()
	}
}

func (r *observedRegistry) touchContact(id, name string) {
	if r != nil {
		r.inner.TouchContact(id, name)
	}
}

func (r *observedRegistry) touchRoom(roomID, topic string, members ...string) {
	if r != nil {
		r.inner.TouchRoom(roomID, topic, members...)
	}
}

func (r *observedRegistry) contact(id string) (observedContact, bool) {
	if r == nil {
		return observedContact{}, false
	}
	c, ok := r.inner.Contact(id)
	if !ok {
		return observedContact{}, false
	}
	return observedContact{id: c.ID, name: c.Name}, true
}

func (r *observedRegistry) contactIDs() []string {
	if r == nil {
		return nil
	}
	return r.inner.ContactIDs()
}

func (r *observedRegistry) room(id string) (string, []string, bool) {
	if r == nil {
		return "", nil, false
	}
	return r.inner.Room(id)
}

func (r *observedRegistry) roomIDs() []string {
	if r == nil {
		return nil
	}
	return r.inner.RoomIDs()
}

type outboxRecallStore struct {
	inner *cache.OutboxRecall
}

func newOutboxRecallStore(limit int) *outboxRecallStore {
	return &outboxRecallStore{inner: cache.NewOutboxRecall(limit)}
}

func (s *outboxRecallStore) put(messageID string, req driver.RecallRequest) {
	if s != nil {
		s.inner.Put(messageID, req)
	}
}

func (s *outboxRecallStore) get(messageID string) (driver.RecallRequest, bool) {
	if s == nil {
		return driver.RecallRequest{}, false
	}
	return s.inner.Get(messageID)
}

func (s *outboxRecallStore) remove(messageID string) {
	if s != nil {
		s.inner.Remove(messageID)
	}
}

func (s *outboxRecallStore) clear() {
	if s != nil {
		s.inner.Clear()
	}
}

func (p *PuppetLinux) observeMessageEntities(peer, sender string, mentions []string) {
	if p.observed == nil {
		return
	}
	if isChatroom(peer) {
		members := make([]string, 0, 1+len(mentions))
		if sender != "" {
			members = append(members, sender)
		}
		members = append(members, mentions...)
		p.observed.touchRoom(peer, "", members...)
	} else if peer != "" {
		p.observed.touchContact(peer, "")
	}
	if sender != "" {
		p.observed.touchContact(sender, "")
	}
	for _, mention := range mentions {
		p.observed.touchContact(mention, "")
	}
}

func (p *PuppetLinux) recordOutboxRecall(messageID, peer, serverID string, localSeq uint64, createdAt time.Time) {
	if p.outboxRecall == nil || messageID == "" || serverID == "" ||
		localSeq == 0 || localSeq > math.MaxUint32 ||
		createdAt.Unix() <= 0 || createdAt.Unix() > math.MaxUint32 {
		return
	}
	if !validRecallPeer(peer) || !validRecallServerID(serverID) {
		return
	}
	p.outboxRecall.put(messageID, driver.RecallRequest{
		PeerUsername:    peer,
		ServerMessageID: serverID,
		LocalID:         uint32(localSeq),
		CreateTime:      uint32(createdAt.Unix()),
	})
}

func (p *PuppetLinux) dirtyLocalCaches(selfID string) {
	if selfID != "" {
		_ = p.DirtyPayload(schemas.PayloadTypeContact, selfID)
	}
	if p.inventory != nil {
		for _, id := range p.inventory.contactIDs() {
			_ = p.DirtyPayload(schemas.PayloadTypeContact, id)
		}
		for _, id := range p.inventory.roomIDs() {
			_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, id)
			_ = p.DirtyPayload(schemas.PayloadTypeRoom, id)
		}
	}
	if p.observed != nil {
		for _, id := range p.observed.contactIDs() {
			_ = p.DirtyPayload(schemas.PayloadTypeContact, id)
		}
		for _, id := range p.observed.roomIDs() {
			_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, id)
			_ = p.DirtyPayload(schemas.PayloadTypeRoom, id)
		}
	}
	if p.overlay != nil {
		for _, id := range p.overlay.createdRooms() {
			_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, id)
			_ = p.DirtyPayload(schemas.PayloadTypeRoom, id)
		}
	}
	if p.store != nil {
		for _, message := range p.store.list() {
			_ = p.DirtyPayload(schemas.PayloadTypeMessage, message.ID.String())
		}
	}
	p.friendMu.Lock()
	friendIDs := make([]string, 0, len(p.friendRequests))
	for id := range p.friendRequests {
		friendIDs = append(friendIDs, id)
	}
	p.friendMu.Unlock()
	for _, id := range friendIDs {
		_ = p.DirtyPayload(schemas.PayloadTypeFriendship, id)
	}
}

func parseMentionIDs(source model.DecodedField) []string {
	if source.Text == nil || *source.Text == "" {
		return nil
	}
	return msgxml.ParseMentionIDs(*source.Text)
}

func mapMessageTypeForMessage(message model.Message) schemas.MessageType {
	if message.Type != 49 {
		return mapMessageType(message.Type)
	}
	switch appMessageSubtype(message) {
	case 3, 4, 5:
		return schemas.MessageTypeURL
	case 6:
		return schemas.MessageTypeAttachment
	case 19:
		return schemas.MessageTypeChatHistory
	case 33, 36:
		return schemas.MessageTypeMiniProgram
	case 2000:
		return schemas.MessageTypeTransfer
	case 2001:
		return schemas.MessageTypeRedEnvelope
	default:
		return schemas.MessageTypeAttachment
	}
}

func appMessageSubtype(message model.Message) int {
	content, _ := messageCardContent(message)
	return msgxml.AppSubtype(message.LocalType, content)
}

func (p *PuppetLinux) messageFileName(message model.Message, msgType schemas.MessageType) string {
	if p.outboxMedia != nil {
		if entry, ok := p.outboxMedia.get(message.ID.String()); ok && entry.name != "" {
			return entry.name
		}
	}
	if message.Type == 49 && msgType == schemas.MessageTypeAttachment {
		if content, ok := messageCardContent(message); ok && content != "" {
			if title := msgxml.AttachmentTitle(content); title != "" {
				return safeFileBoxName(title, "")
			}
		}
	}
	return ""
}
