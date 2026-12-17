package puppetlinux

import "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/cache"

type roomOverlay struct {
	removed         bool
	created         bool
	topic           string
	hasTopic        bool
	announcement    string
	hasAnnouncement bool
	members         []string
	added           map[string]bool
	removedMembers  map[string]bool
}

type mutationOverlay struct {
	inner *cache.Overlay
}

func newMutationOverlay() *mutationOverlay {
	return &mutationOverlay{inner: cache.NewOverlay()}
}

func (o *mutationOverlay) clear() {
	if o != nil {
		o.inner.Clear()
	}
}

func (o *mutationOverlay) recordCreated(name, topic string, members []string) {
	if o != nil {
		o.inner.RecordCreated(name, topic, members)
	}
}

func (o *mutationOverlay) recordTopic(name, topic string) {
	if o != nil {
		o.inner.RecordTopic(name, topic)
	}
}

func (o *mutationOverlay) recordAnnouncement(name, announcement string) {
	if o != nil {
		o.inner.RecordAnnouncement(name, announcement)
	}
}

func (o *mutationOverlay) recordMembers(name string, members []string, add bool) {
	if o != nil {
		o.inner.RecordMembers(name, members, add)
	}
}

func (o *mutationOverlay) recordRemoved(name string) {
	if o != nil {
		o.inner.RecordRemoved(name)
	}
}

func (o *mutationOverlay) recordAlias(contactID, alias string) {
	if o != nil {
		o.inner.RecordAlias(contactID, alias)
	}
}

func (o *mutationOverlay) alias(contactID string) (string, bool) {
	if o == nil {
		return "", false
	}
	return o.inner.Alias(contactID)
}

func (o *mutationOverlay) room(name string) (roomOverlay, bool) {
	if o == nil {
		return roomOverlay{}, false
	}
	r, ok := o.inner.Room(name)
	if !ok {
		return roomOverlay{}, false
	}
	return roomOverlay{
		removed:         r.Removed,
		created:         r.Created,
		topic:           r.Topic,
		hasTopic:        r.HasTopic,
		announcement:    r.Announcement,
		hasAnnouncement: r.HasAnnouncement,
		members:         r.Members,
		added:           r.Added,
		removedMembers:  r.RemovedMembers,
	}, true
}

func (o *mutationOverlay) createdRooms() []string {
	if o == nil {
		return nil
	}
	return o.inner.CreatedRooms()
}

func (o *mutationOverlay) removed(name string) bool {
	return o != nil && o.inner.Removed(name)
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
