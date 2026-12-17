package cache

import "sync"

// RoomOverlay captures local in-flight room mutations for immediate read-your-writes
// visibility ahead of eventual NewSync confirmation.
type RoomOverlay struct {
	Removed         bool
	Created         bool
	Topic           string
	HasTopic        bool
	Announcement    string
	HasAnnouncement bool
	Members         []string
	Added           map[string]bool
	RemovedMembers  map[string]bool
}

// Overlay stores session-scoped room and contact alias mutations in memory.
type Overlay struct {
	mu      sync.Mutex
	rooms   map[string]*RoomOverlay
	aliases map[string]*string
}

func NewOverlay() *Overlay {
	return &Overlay{
		rooms:   make(map[string]*RoomOverlay),
		aliases: make(map[string]*string),
	}
}

func (o *Overlay) Clear() {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.rooms = make(map[string]*RoomOverlay)
	o.aliases = make(map[string]*string)
	o.mu.Unlock()
}

func (o *Overlay) roomLocked(name string) *RoomOverlay {
	room := o.rooms[name]
	if room == nil {
		room = &RoomOverlay{Added: make(map[string]bool), RemovedMembers: make(map[string]bool)}
		o.rooms[name] = room
	}
	return room
}

func (o *Overlay) RecordCreated(name, topic string, members []string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	room := o.roomLocked(name)
	room.Removed = false
	room.Created = true
	room.Topic = topic
	room.HasTopic = true
	room.Announcement = ""
	room.HasAnnouncement = true
	room.Members = uniqueStrings(members)
	room.Added = make(map[string]bool)
	room.RemovedMembers = make(map[string]bool)
	o.mu.Unlock()
}

func (o *Overlay) RecordTopic(name, topic string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	room := o.roomLocked(name)
	room.Topic = topic
	room.HasTopic = true
	o.mu.Unlock()
}

func (o *Overlay) RecordAnnouncement(name, announcement string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	room := o.roomLocked(name)
	room.Announcement = announcement
	room.HasAnnouncement = true
	o.mu.Unlock()
}

func (o *Overlay) RecordMembers(name string, members []string, add bool) {
	if o == nil {
		return
	}
	o.mu.Lock()
	room := o.roomLocked(name)
	if room.Created {
		current := make(map[string]bool, len(room.Members))
		for _, member := range room.Members {
			current[member] = true
		}
		for _, member := range members {
			if add {
				if !current[member] {
					room.Members = append(room.Members, member)
					current[member] = true
				}
				continue
			}
			delete(current, member)
			filtered := room.Members[:0]
			for _, existing := range room.Members {
				if current[existing] {
					filtered = append(filtered, existing)
				}
			}
			room.Members = filtered
		}
		o.mu.Unlock()
		return
	}
	for _, member := range members {
		if add {
			delete(room.RemovedMembers, member)
			room.Added[member] = true
			continue
		}
		delete(room.Added, member)
		room.RemovedMembers[member] = true
	}
	o.mu.Unlock()
}

func (o *Overlay) RecordRemoved(name string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	room := o.roomLocked(name)
	room.Removed = true
	o.mu.Unlock()
}

func (o *Overlay) RecordAlias(contactID, alias string) {
	if o == nil {
		return
	}
	value := alias
	o.mu.Lock()
	o.aliases[contactID] = &value
	o.mu.Unlock()
}

func (o *Overlay) Alias(contactID string) (string, bool) {
	if o == nil {
		return "", false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	value, ok := o.aliases[contactID]
	if !ok {
		return "", false
	}
	return *value, true
}

func (o *Overlay) Room(name string) (RoomOverlay, bool) {
	if o == nil {
		return RoomOverlay{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	room, ok := o.rooms[name]
	if !ok {
		return RoomOverlay{}, false
	}
	return cloneRoomOverlay(room), true
}

func (o *Overlay) CreatedRooms() []string {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var ids []string
	for name, room := range o.rooms {
		if room.Created && !room.Removed {
			ids = append(ids, name)
		}
	}
	return ids
}

func (o *Overlay) Removed(name string) bool {
	room, ok := o.Room(name)
	return ok && room.Removed
}

func cloneRoomOverlay(room *RoomOverlay) RoomOverlay {
	out := *room
	out.Members = append([]string(nil), room.Members...)
	out.Added = make(map[string]bool, len(room.Added))
	for member := range room.Added {
		out.Added[member] = true
	}
	out.RemovedMembers = make(map[string]bool, len(room.RemovedMembers))
	for member := range room.RemovedMembers {
		out.RemovedMembers[member] = true
	}
	return out
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
