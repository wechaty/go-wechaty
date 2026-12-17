package cache

import (
	"sort"
	"sync"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

const (
	MaxObservedContacts = 10000
	MaxObservedRooms    = 2000
)

// ObservedContact is a minimal contact record synthesized from live traffic.
type ObservedContact struct {
	ID   string
	Name string
}

type observedRoom struct {
	id      string
	topic   string
	members map[string]struct{}
}

// Observed tracks minimal contact and room identities observed through live
// sync, sends, friendships, and mutations so Ready() chains work without a
// static desktop profile.
type Observed struct {
	mu           sync.Mutex
	contacts     map[string]ObservedContact
	contactOrder []string
	rooms        map[string]*observedRoom
	roomOrder    []string
}

func NewObserved() *Observed {
	return &Observed{
		contacts: make(map[string]ObservedContact),
		rooms:    make(map[string]*observedRoom),
	}
}

func (r *Observed) Clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.contacts = make(map[string]ObservedContact)
	r.contactOrder = nil
	r.rooms = make(map[string]*observedRoom)
	r.roomOrder = nil
	r.mu.Unlock()
}

func (r *Observed) TouchContact(id, name string) {
	if r == nil || id == "" || msgxml.IsChatroom(id) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.contacts[id]
	if ok {
		if name != "" && (existing.Name == "" || existing.Name == id) {
			existing.Name = name
			r.contacts[id] = existing
		}
		return
	}
	if name == "" {
		name = id
	}
	r.contacts[id] = ObservedContact{ID: id, Name: name}
	r.contactOrder = append(r.contactOrder, id)
	for len(r.contactOrder) > MaxObservedContacts {
		oldest := r.contactOrder[0]
		r.contactOrder = r.contactOrder[1:]
		delete(r.contacts, oldest)
	}
}

func (r *Observed) TouchRoom(roomID, topic string, members ...string) {
	if r == nil || roomID == "" || !msgxml.IsChatroom(roomID) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[roomID]
	if !ok {
		room = &observedRoom{
			id:      roomID,
			topic:   roomID,
			members: make(map[string]struct{}),
		}
		r.rooms[roomID] = room
		r.roomOrder = append(r.roomOrder, roomID)
		for len(r.roomOrder) > MaxObservedRooms {
			oldest := r.roomOrder[0]
			r.roomOrder = r.roomOrder[1:]
			delete(r.rooms, oldest)
		}
	}
	if topic != "" {
		room.topic = topic
	}
	for _, member := range members {
		if member != "" && !msgxml.IsChatroom(member) {
			room.members[member] = struct{}{}
		}
	}
}

func (r *Observed) Contact(id string) (ObservedContact, bool) {
	if r == nil || id == "" {
		return ObservedContact{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.contacts[id]
	return c, ok
}

func (r *Observed) ContactIDs() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.contacts))
	for id := range r.contacts {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (r *Observed) Room(id string) (topic string, members []string, ok bool) {
	if r == nil || id == "" {
		return "", nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	room, exists := r.rooms[id]
	if !exists {
		return "", nil, false
	}
	members = make([]string, 0, len(room.members))
	for m := range room.members {
		members = append(members, m)
	}
	sort.Strings(members)
	return room.topic, members, true
}

func (r *Observed) RoomIDs() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.rooms))
	for id := range r.rooms {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
