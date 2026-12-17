package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

const (
	maxFriendRequestBytes  = 256 << 10
	maxFriendRequestNodes  = 4096
	maxFriendUsernameBytes = 512
	maxFriendTicketBytes   = 65536
	maxFriendContentBytes  = 4096
	friendRequestTTL       = 24 * time.Hour
	maxFriendRequests      = 64
)

type incomingFriendRequest struct {
	id        string
	contactID string
	ticket    string
	hello     string
	stranger  string
	scene     uint32
	timestamp int64
	received  time.Time
}

// FriendshipAccept accepts one incoming verification request previously seen
// in NewSync. Tickets are process-local, private, and never returned.
func (p *PuppetLinux) FriendshipAccept(friendshipID string) error {
	request, ok := p.friendRequest(friendshipID)
	if !ok {
		return ErrFriendRequestMissing
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := session.AcceptFriend(ctx, request.contactID, request.ticket, request.scene); err != nil {
		if errors.Is(err, driver.ErrSessionStopped) {
			return err
		}
		var rejected *driver.ServiceRejected
		if errors.As(err, &rejected) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrFriendRequestUncertain, err)
	}
	p.forgetFriendRequest(request)
	return nil
}

// FriendshipRawPayload returns the cached incoming verification payload. The
// private ticket is intentionally omitted; Accept uses the cached copy.
func (p *PuppetLinux) FriendshipRawPayload(id string) (*schemas.FriendshipPayload, error) {
	request, ok := p.friendRequest(id)
	if !ok {
		return nil, ErrNotFound
	}
	scene := schemas.FriendshipSceneTypeUnknown
	if request.scene <= 255 {
		scene = schemas.FriendshipSceneType(request.scene)
	}
	return &schemas.FriendshipPayload{
		FriendshipPayloadReceive: schemas.FriendshipPayloadReceive{
			FriendshipPayloadBase: schemas.FriendshipPayloadBase{
				Id:        request.id,
				ContactId: request.contactID,
				Hello:     request.hello,
				Timestamp: request.timestamp,
			},
			Type:     schemas.FriendshipTypeReceive,
			Scene:    scene,
			Stranger: request.stranger,
		},
	}, nil
}

func (p *PuppetLinux) rememberFriendRequest(event driver.SyncMessage, text string) {
	contactID, request, ok := parseIncomingFriendRequest(text)
	if !ok || contactID == p.SelfID() {
		return
	}
	id := "friendship:" + event.DedupeKey
	if event.DedupeKey == "" {
		id = "friendship:" + event.Peer + ":" + strconv.FormatInt(event.CreatedAt.Unix(), 10)
	}
	request.id = id
	request.contactID = contactID
	request.timestamp = event.CreatedAt.Unix()
	request.received = time.Now()
	newEvent := false
	p.friendMu.Lock()
	if p.friendRequests == nil {
		p.friendRequests = make(map[string]incomingFriendRequest)
	}
	if p.friendRequestByContact == nil {
		p.friendRequestByContact = make(map[string]string)
	}
	if _, exists := p.friendRequests[id]; !exists {
		newEvent = true
	}
	p.pruneFriendRequestsLocked(request.received)
	if previous, ok := p.friendRequestByContact[contactID]; ok && previous != id {
		delete(p.friendRequests, previous)
	}
	if len(p.friendRequests) >= maxFriendRequests {
		p.removeOldestFriendRequestLocked()
	}
	p.friendRequests[id] = request
	p.friendRequestByContact[contactID] = id
	p.friendMu.Unlock()
	p.observed.touchContact(contactID, "")
	if newEvent {
		p.Emit(schemas.PuppetEventNameFriendship, &schemas.EventFriendshipPayload{FriendshipID: id})
	}
}

func (p *PuppetLinux) friendRequest(key string) (incomingFriendRequest, bool) {
	now := time.Now()
	p.friendMu.Lock()
	defer p.friendMu.Unlock()
	request, ok := p.friendRequests[key]
	if !ok {
		if id, mapped := p.friendRequestByContact[key]; mapped {
			request, ok = p.friendRequests[id]
		}
	}
	if !ok {
		return incomingFriendRequest{}, false
	}
	if now.Sub(request.received) > friendRequestTTL {
		p.deleteFriendRequestLocked(request)
		return incomingFriendRequest{}, false
	}
	return request, true
}

func (p *PuppetLinux) forgetFriendRequest(request incomingFriendRequest) {
	p.friendMu.Lock()
	p.deleteFriendRequestLocked(request)
	p.friendMu.Unlock()
}

func (p *PuppetLinux) deleteFriendRequestLocked(request incomingFriendRequest) {
	delete(p.friendRequests, request.id)
	if id, ok := p.friendRequestByContact[request.contactID]; ok && id == request.id {
		delete(p.friendRequestByContact, request.contactID)
	}
}

func (p *PuppetLinux) pruneFriendRequestsLocked(now time.Time) {
	for id, request := range p.friendRequests {
		if now.Sub(request.received) <= friendRequestTTL {
			continue
		}
		delete(p.friendRequests, id)
		if mapped, ok := p.friendRequestByContact[request.contactID]; ok && mapped == id {
			delete(p.friendRequestByContact, request.contactID)
		}
	}
}

func (p *PuppetLinux) removeOldestFriendRequestLocked() {
	oldestID := ""
	var oldest incomingFriendRequest
	for id, request := range p.friendRequests {
		if oldestID == "" || request.received.Before(oldest.received) {
			oldestID, oldest = id, request
		}
	}
	if oldestID != "" {
		p.deleteFriendRequestLocked(oldest)
	}
}

func parseIncomingFriendRequest(text string) (string, incomingFriendRequest, bool) {
	root, err := parseXMLTree(text, "msg", maxFriendRequestBytes, maxFriendRequestNodes)
	if err != nil || root.Name.Local != "msg" {
		return "", incomingFriendRequest{}, false
	}
	from, ok := nodeAttribute(root, "fromusername")
	if !ok {
		return "", incomingFriendRequest{}, false
	}
	if from == "" {
		from, _ = nodeAttribute(root, "encryptusername")
	}
	if !validFriendRequestText(from, maxFriendUsernameBytes, false) {
		return "", incomingFriendRequest{}, false
	}
	for _, r := range from {
		if unicode.IsSpace(r) {
			return "", incomingFriendRequest{}, false
		}
	}
	opcode, err := strconv.ParseUint(mustFriendAttribute(root, "opcode"), 10, 32)
	if err != nil || opcode < 1 || opcode > 6 {
		return "", incomingFriendRequest{}, false
	}
	rawScene, err := strconv.ParseUint(mustFriendAttribute(root, "scene"), 10, 32)
	if err != nil || rawScene == 0 {
		return "", incomingFriendRequest{}, false
	}
	ticket, _ := nodeAttribute(root, "ticket")
	if !validFriendRequestText(ticket, maxFriendTicketBytes, false) {
		return "", incomingFriendRequest{}, false
	}
	hello, ok := nodeAttribute(root, "content")
	if !ok || !validFriendRequestText(hello, maxFriendContentBytes, true) {
		return "", incomingFriendRequest{}, false
	}
	stranger := ""
	if value, ok := nodeAttribute(root, "encryptusername"); ok &&
		validFriendRequestText(value, maxFriendUsernameBytes, true) {
		stranger = value
	}
	return from, incomingFriendRequest{
		ticket:   ticket,
		hello:    hello,
		stranger: stranger,
		scene:    uint32(rawScene),
	}, true
}

func mustFriendAttribute(node *cardNode, name string) string {
	value, _ := nodeAttribute(node, name)
	return value
}

func validFriendRequestText(value string, max int, empty bool) bool {
	if (!empty && value == "") || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
