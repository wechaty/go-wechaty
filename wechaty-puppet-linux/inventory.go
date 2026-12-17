package puppetlinux

import (
	"context"
	"encoding/xml"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const (
	maxOnlineAvatars      = 512
	maxOnlineAvatarBytes  = 32 << 20
	maxInitContactPages   = 100
	hydrateChunkSize      = 20
	maxStatusNotifyBytes  = 64 << 10
	defaultInventoryGrace = 20 * time.Second
)

type inflightCall struct {
	done chan struct{}
	err  error
}

// onlineInventory holds live contact, room, member, announcement, and avatar
// caches populated from native online RPCs, NewSync ModContact/DelContact, and
// optional RuntimeStateStore persistence.
type onlineInventory struct {
	mu          sync.Mutex
	contactSeq  uint32
	roomSeq     uint32
	modSeq      int64
	contacts    map[string]driver.RuntimeContact
	rooms       map[string]driver.RuntimeRoom
	avatars     map[string]model.CachedBytes
	avatarOrder []string
	avatarBytes int64
	dirty       bool

	sfMu     sync.Mutex
	inFlight map[string]*inflightCall
}

func newOnlineInventory() *onlineInventory {
	return &onlineInventory{
		contacts: make(map[string]driver.RuntimeContact),
		rooms:    make(map[string]driver.RuntimeRoom),
		avatars:  make(map[string]model.CachedBytes),
		inFlight: make(map[string]*inflightCall),
	}
}

func (o *onlineInventory) clear() {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.contactSeq = 0
	o.roomSeq = 0
	o.modSeq = 0
	o.contacts = make(map[string]driver.RuntimeContact)
	o.rooms = make(map[string]driver.RuntimeRoom)
	o.avatars = make(map[string]model.CachedBytes)
	o.avatarOrder = nil
	o.avatarBytes = 0
	o.dirty = false
	o.mu.Unlock()
}

func (o *onlineInventory) doSingleflight(key string, fn func() error) error {
	o.sfMu.Lock()
	if call, ok := o.inFlight[key]; ok {
		o.sfMu.Unlock()
		<-call.done
		return call.err
	}
	call := &inflightCall{done: make(chan struct{})}
	o.inFlight[key] = call
	o.sfMu.Unlock()

	call.err = fn()

	o.sfMu.Lock()
	delete(o.inFlight, key)
	close(call.done)
	o.sfMu.Unlock()
	return call.err
}

func (o *onlineInventory) loadSnapshot(state *driver.RuntimeState) {
	if o == nil || state == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.contactSeq = state.ContactSequence
	o.roomSeq = state.RoomSequence
	for id, c := range state.Contacts {
		if id != "" {
			o.contacts[id] = c
		}
	}
	for id, r := range state.Rooms {
		if id != "" {
			o.rooms[id] = cloneRuntimeRoom(r)
		}
	}
}

func (o *onlineInventory) snapshotIfDirty() (*driver.RuntimeState, bool) {
	if o == nil {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.dirty {
		return nil, false
	}
	o.dirty = false
	contacts := make(map[string]driver.RuntimeContact, len(o.contacts))
	for id, c := range o.contacts {
		contacts[id] = c
	}
	rooms := make(map[string]driver.RuntimeRoom, len(o.rooms))
	for id, r := range o.rooms {
		rooms[id] = cloneRuntimeRoom(r)
	}
	return &driver.RuntimeState{
		Version:         1,
		ContactSequence: o.contactSeq,
		RoomSequence:    o.roomSeq,
		Contacts:        contacts,
		Rooms:           rooms,
	}, true
}

func cloneRuntimeRoom(r driver.RuntimeRoom) driver.RuntimeRoom {
	out := r
	out.AdminIDs = append([]string(nil), r.AdminIDs...)
	out.MemberIDs = append([]string(nil), r.MemberIDs...)
	out.Members = append([]driver.RuntimeRoomMember(nil), r.Members...)
	return out
}

func (o *onlineInventory) sequences() (uint32, uint32) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.contactSeq, o.roomSeq
}

func (o *onlineInventory) setSequences(contactSeq, roomSeq uint32) {
	o.mu.Lock()
	o.contactSeq = contactSeq
	o.roomSeq = roomSeq
	o.dirty = true
	o.mu.Unlock()
}

func (o *onlineInventory) upsertContact(sc driver.SyncContact) {
	if o == nil || sc.Username == "" || isChatroom(sc.Username) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	prev := o.contacts[sc.Username]
	next := prev
	next.Username = sc.Username
	if sc.Nickname != "" {
		next.Nickname = sc.Nickname
	}
	if sc.Remark != "" || prev.Remark == "" {
		next.Remark = sc.Remark
	}
	if sc.Alias != "" {
		next.Alias = sc.Alias
	}
	if sc.LargeAvatarURL != "" {
		next.LargeAvatarURL = sc.LargeAvatarURL
	}
	if sc.SmallAvatarURL != "" {
		next.SmallAvatarURL = sc.SmallAvatarURL
	}
	if sc.Sex != 0 {
		next.Sex = sc.Sex
	}
	if sc.Province != "" {
		next.Province = sc.Province
	}
	if sc.City != "" {
		next.City = sc.City
	}
	if sc.Signature != "" {
		next.Signature = sc.Signature
	}
	// Bit 0 (0x01) marks a friend; bit 6 (0x40) marks a starred contact in ModContact.
	if sc.BitMask != 0 {
		if sc.BitMask&1 != 0 {
			next.Friend = sc.BitVal&1 != 0
		}
		if sc.BitMask&0x40 != 0 {
			next.Star = sc.BitVal&0x40 != 0
		}
	} else {
		if !prev.Friend {
			next.Friend = sc.BitVal&1 != 0
		}
		if !prev.Star {
			next.Star = sc.BitVal&0x40 != 0
		}
	}
	next.Hydrated = true
	o.contacts[sc.Username] = next
	o.dirty = true
}

func (o *onlineInventory) markContactHydrated(username string) {
	if o == nil || username == "" || isChatroom(username) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	c, exists := o.contacts[username]
	if !exists {
		c = driver.RuntimeContact{Username: username}
	}
	if !c.Hydrated {
		c.Hydrated = true
		o.contacts[username] = c
		o.dirty = true
	}
}

func (o *onlineInventory) ensureStubContact(username string) {
	if o == nil || username == "" || isChatroom(username) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, exists := o.contacts[username]; !exists {
		o.contacts[username] = driver.RuntimeContact{Username: username}
		o.dirty = true
	}
}

func (o *onlineInventory) ensureStubRoom(roomID string) {
	if o == nil || !isChatroom(roomID) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, exists := o.rooms[roomID]; !exists {
		o.rooms[roomID] = driver.RuntimeRoom{ID: roomID}
		o.dirty = true
	}
}

func (o *onlineInventory) touchRoomActivity(roomID string, activeAt int64) {
	if o == nil || !isChatroom(roomID) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	room := o.rooms[roomID]
	room.ID = roomID
	if activeAt > room.LastActiveAt {
		room.LastActiveAt = activeAt
		o.dirty = true
	} else if _, exists := o.rooms[roomID]; !exists {
		o.dirty = true
	}
	o.rooms[roomID] = room
}

func (o *onlineInventory) touchRoomSyncMod(roomID string) {
	if o == nil || !isChatroom(roomID) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.modSeq++
	room := o.rooms[roomID]
	room.ID = roomID
	if room.LastActiveAt < o.modSeq {
		room.LastActiveAt = o.modSeq
		o.dirty = true
	}
	o.rooms[roomID] = room
}

func (o *onlineInventory) deleteContact(username string) {
	if o == nil || username == "" {
		return
	}
	o.mu.Lock()
	if _, ok := o.contacts[username]; ok {
		delete(o.contacts, username)
		o.dirty = true
	}
	o.mu.Unlock()
}

func (o *onlineInventory) upsertRoomFromContact(sc driver.SyncContact) (prev driver.RuntimeRoom, hadPrev bool) {
	if o == nil || !isChatroom(sc.Username) {
		return driver.RuntimeRoom{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	prev, hadPrev = o.rooms[sc.Username]
	next := cloneRuntimeRoom(prev)
	next.ID = sc.Username
	if sc.Nickname != "" {
		next.Topic = sc.Nickname
	}
	if sc.ChatRoomOwner != "" {
		next.Owner = sc.ChatRoomOwner
	}
	if sc.SmallAvatarURL != "" {
		next.AvatarURL = sc.SmallAvatarURL
	} else if sc.LargeAvatarURL != "" && next.AvatarURL == "" {
		next.AvatarURL = sc.LargeAvatarURL
	}
	o.rooms[sc.Username] = next
	o.dirty = true
	return cloneRuntimeRoom(prev), hadPrev
}

func (o *onlineInventory) applyRoomRoster(roster driver.RoomRoster) (prevMembers, newMembers []string) {
	if o == nil || roster.RoomID == "" {
		return nil, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	prev := o.rooms[roster.RoomID]
	prevMembers = append([]string(nil), prev.MemberIDs...)
	next := cloneRuntimeRoom(prev)
	next.ID = roster.RoomID
	if roster.Version != 0 {
		next.RosterVersion = roster.Version
	}
	if roster.Owner != "" {
		next.Owner = roster.Owner
	}
	if roster.HasAdminIDs {
		next.AdminIDs = append([]string(nil), roster.AdminIDs...)
	}
	byID := make(map[string]driver.RuntimeRoomMember, len(prev.Members)+len(roster.Members))
	for _, m := range prev.Members {
		byID[m.Username] = m
	}
	for _, m := range roster.Members {
		entry := byID[m.Username]
		entry.Username = m.Username
		if m.Nickname != "" {
			entry.Nickname = m.Nickname
		}
		if m.RoomDisplayName != "" {
			entry.RoomDisplayName = m.RoomDisplayName
		}
		byID[m.Username] = entry
	}
	if roster.HasFullMemberIDs {
		next.MemberIDs = append([]string(nil), roster.FullMemberIDs...)
	} else if len(roster.Members) > 0 {
		ids := make([]string, 0, len(roster.Members))
		for _, m := range roster.Members {
			ids = append(ids, m.Username)
		}
		next.MemberIDs = ids
	}
	members := make([]driver.RuntimeRoomMember, 0, len(byID))
	for _, m := range byID {
		members = append(members, m)
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Username < members[j].Username })
	next.Members = members
	o.rooms[roster.RoomID] = next
	o.dirty = true
	return prevMembers, append([]string(nil), next.MemberIDs...)
}

func (o *onlineInventory) applyGroupDetail(detail driver.GroupDetail) {
	if o == nil || detail.GroupID == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	next := cloneRuntimeRoom(o.rooms[detail.GroupID])
	next.ID = detail.GroupID
	next.Announcement = detail.Announcement
	next.HasAnnouncement = true
	o.rooms[detail.GroupID] = next
	o.dirty = true
}

func (o *onlineInventory) deleteRoom(roomID string) (prev driver.RuntimeRoom, existed bool) {
	if o == nil || roomID == "" {
		return driver.RuntimeRoom{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	prev, existed = o.rooms[roomID]
	if existed {
		delete(o.rooms, roomID)
		o.dirty = true
	}
	return cloneRuntimeRoom(prev), existed
}

func (o *onlineInventory) contact(id string) (driver.RuntimeContact, bool) {
	if o == nil || id == "" {
		return driver.RuntimeContact{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	c, ok := o.contacts[id]
	return c, ok
}

func (o *onlineInventory) contactIDs() []string {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]string, 0, len(o.contacts))
	for id := range o.contacts {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (o *onlineInventory) room(id string) (driver.RuntimeRoom, bool) {
	if o == nil || id == "" {
		return driver.RuntimeRoom{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.rooms[id]
	if !ok {
		return driver.RuntimeRoom{}, false
	}
	return cloneRuntimeRoom(r), true
}

func (o *onlineInventory) roomIDs() []string {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	type roomEntry struct {
		id       string
		activeAt int64
	}
	entries := make([]roomEntry, 0, len(o.rooms))
	for id, room := range o.rooms {
		entries = append(entries, roomEntry{id: id, activeAt: room.LastActiveAt})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].activeAt != entries[j].activeAt {
			return entries[i].activeAt > entries[j].activeAt
		}
		return entries[i].id < entries[j].id
	})
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.id
	}
	return out
}

func (o *onlineInventory) avatar(id string) (model.CachedBytes, bool) {
	if o == nil || id == "" {
		return model.CachedBytes{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	entry, ok := o.avatars[id]
	if !ok {
		return model.CachedBytes{}, false
	}
	entry.Bytes = append([]byte(nil), entry.Bytes...)
	return entry, true
}

func (o *onlineInventory) putAvatar(id string, entry model.CachedBytes) {
	if o == nil || id == "" || len(entry.Bytes) == 0 || int64(len(entry.Bytes)) > maxOnlineAvatarBytes {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if old, exists := o.avatars[id]; exists {
		o.avatarBytes -= int64(len(old.Bytes))
	} else {
		o.avatarOrder = append(o.avatarOrder, id)
	}
	size := int64(len(entry.Bytes))
	for (len(o.avatarOrder) > maxOnlineAvatars || o.avatarBytes+size > maxOnlineAvatarBytes) && len(o.avatarOrder) > 0 {
		oldest := o.avatarOrder[0]
		o.avatarOrder = o.avatarOrder[1:]
		if old, ok := o.avatars[oldest]; ok {
			o.avatarBytes -= int64(len(old.Bytes))
			delete(o.avatars, oldest)
		}
	}
	entry.Bytes = append([]byte(nil), entry.Bytes...)
	o.avatars[id] = entry
	o.avatarBytes += size
}

func (p *PuppetLinux) inventorySession() (driver.InventorySession, time.Duration, bool) {
	p.mu.Lock()
	session := p.session
	timeout := p.opts.SendTimeout
	p.mu.Unlock()
	if session == nil {
		return nil, 0, false
	}
	inv, ok := session.(driver.InventorySession)
	if !ok {
		return nil, 0, false
	}
	if timeout <= 0 {
		timeout = defaultInventoryGrace
	}
	return inv, timeout, true
}

func (p *PuppetLinux) loadRuntimeState(account string) {
	if p.runtimeStore == nil || account == "" || p.inventory == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, err := p.runtimeStore.LoadRuntimeState(ctx, account)
	if err != nil {
		p.emitError(err)
		return
	}
	if state != nil {
		p.inventory.loadSnapshot(state)
	}
}

func (p *PuppetLinux) persistRuntimeState(ctx context.Context) {
	if p.runtimeStore == nil || p.inventory == nil {
		return
	}
	account := p.SelfID()
	if account == "" {
		return
	}
	snapshot, ok := p.inventory.snapshotIfDirty()
	if !ok {
		return
	}
	if err := p.runtimeStore.SaveRuntimeState(ctx, account, snapshot); err != nil && ctx.Err() == nil {
		p.emitError(err)
	}
}

// bootstrapInventory runs bounded CGI 851 initcontact pagination on startup so
// ContactList and RoomList are populated without a desktop profile.
func (p *PuppetLinux) bootstrapInventory(ctx context.Context, session driver.AccountSession) {
	if p.opts.DisableBootstrap || p.inventory == nil {
		return
	}
	inv, ok := session.(driver.InventorySession)
	if !ok {
		return
	}
	const bootstrapBudget = 25 * time.Second
	started := time.Now()
	contactSeq, roomSeq := p.inventory.sequences()
	for pageNum := 0; pageNum < maxInitContactPages; pageNum++ {
		if ctx.Err() != nil {
			return
		}
		rpcCtx, rpcCancel := context.WithTimeout(ctx, syncRPCTimeout)
		page, err := inv.InitContacts(rpcCtx, contactSeq, roomSeq)
		rpcCancel()
		if err != nil {
			if ctx.Err() == nil {
				p.emitError(err)
			}
			break
		}
		for _, username := range page.Usernames {
			if isChatroom(username) {
				p.inventory.ensureStubRoom(username)
			} else {
				p.inventory.ensureStubContact(username)
			}
		}
		contactSeq = page.ContactSequence
		roomSeq = page.RoomSequence
		p.inventory.setSequences(contactSeq, roomSeq)
		if !page.More || time.Since(started) >= bootstrapBudget {
			break
		}
	}
	p.persistRuntimeState(ctx)
}

func (p *PuppetLinux) hydrateContactOnline(contactID string) (driver.RuntimeContact, bool) {
	if p.inventory == nil || contactID == "" || isChatroom(contactID) {
		return driver.RuntimeContact{}, false
	}
	inv, timeout, ok := p.inventorySession()
	if !ok {
		return driver.RuntimeContact{}, false
	}
	err := p.inventory.doSingleflight("contact:"+contactID, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		records, err := inv.LookupContacts(ctx, []string{contactID})
		if err != nil {
			return err
		}
		found := false
		for _, rec := range records {
			if rec.Username == contactID {
				found = true
			}
			p.inventory.upsertContact(rec)
		}
		if !found {
			p.inventory.markContactHydrated(contactID)
		}
		p.persistRuntimeState(ctx)
		return nil
	})
	if err != nil {
		return driver.RuntimeContact{}, false
	}
	return p.inventory.contact(contactID)
}

func (p *PuppetLinux) hydrateRoomOnline(roomID string, needRoster, needDetail bool) (driver.RuntimeRoom, bool) {
	if p.inventory == nil || !isChatroom(roomID) {
		return driver.RuntimeRoom{}, false
	}
	inv, timeout, ok := p.inventorySession()
	if !ok {
		return driver.RuntimeRoom{}, false
	}
	existing, hasExisting := p.inventory.room(roomID)
	needContact := !hasExisting || existing.Topic == ""
	if needContact {
		_ = p.inventory.doSingleflight("room-meta:"+roomID, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			records, err := inv.LookupContacts(ctx, []string{roomID})
			if err != nil {
				return err
			}
			for _, rec := range records {
				p.inventory.upsertRoomFromContact(rec)
			}
			p.persistRuntimeState(ctx)
			return nil
		})
	}
	if needRoster {
		_ = p.inventory.doSingleflight("room-roster:"+roomID, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			cur, _ := p.inventory.room(roomID)
			roster, err := inv.LookupRoom(ctx, roomID, cur.RosterVersion)
			if err != nil {
				return err
			}
			p.inventory.applyRoomRoster(roster)
			p.persistRuntimeState(ctx)
			return nil
		})
	}
	if needDetail {
		_ = p.inventory.doSingleflight("room-detail:"+roomID, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			detail, err := inv.GroupDetail(ctx, roomID)
			if err != nil {
				return err
			}
			p.inventory.applyGroupDetail(detail)
			p.persistRuntimeState(ctx)
			return nil
		})
	}
	return p.inventory.room(roomID)
}

func (p *PuppetLinux) fetchAvatarOnline(id string) (*filebox.FileBox, error) {
	if p.inventory == nil || id == "" {
		return nil, ErrUnsupported
	}
	if cached, ok := p.inventory.avatar(id); ok {
		return avatarFileBox(cached)
	}
	inv, timeout, ok := p.inventorySession()
	if !ok {
		return nil, ErrUnsupported
	}
	var avatarURL string
	if isChatroom(id) {
		if room, ok := p.inventory.room(id); ok {
			avatarURL = room.AvatarURL
		}
		if avatarURL == "" {
			if room, ok := p.hydrateRoomOnline(id, false, false); ok {
				avatarURL = room.AvatarURL
			}
		}
	} else {
		if contact, ok := p.inventory.contact(id); ok {
			avatarURL = contactAvatarURL(contact)
		}
		if avatarURL == "" {
			if contact, ok := p.hydrateContactOnline(id); ok {
				avatarURL = contactAvatarURL(contact)
			}
		}
	}
	err := p.inventory.doSingleflight("avatar:"+id, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		data, err := inv.FetchAvatar(ctx, id, avatarURL)
		if err != nil {
			return err
		}
		p.inventory.putAvatar(id, model.CachedBytes{
			Bytes:     data.Bytes,
			MediaType: data.MediaType,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	cached, ok := p.inventory.avatar(id)
	if !ok {
		return nil, ErrNotFound
	}
	return avatarFileBox(cached)
}

func contactAvatarURL(c driver.RuntimeContact) string {
	if c.SmallAvatarURL != "" {
		return c.SmallAvatarURL
	}
	return c.LargeAvatarURL
}

func runtimeContactPayload(c driver.RuntimeContact, aliasOverride string, hasOverride bool, isSelf bool) *schemas.ContactPayload {
	name := c.Nickname
	if name == "" {
		name = c.Username
	}
	alias := c.Remark
	if hasOverride {
		alias = aliasOverride
	}
	weixin := c.Alias
	if weixin == "" {
		weixin = c.Username
	}
	gender := schemas.ContactGenderUnknown
	switch c.Sex {
	case 1:
		gender = schemas.ContactGenderMale
	case 2:
		gender = schemas.ContactGenderFemale
	}
	return &schemas.ContactPayload{
		Id:        c.Username,
		Name:      name,
		Alias:     alias,
		WeiXin:    weixin,
		Avatar:    contactAvatarURL(c),
		Gender:    gender,
		Province:  c.Province,
		City:      c.City,
		Signature: c.Signature,
		Friend:    c.Friend || isSelf,
		Star:      c.Star,
		Type:      contactTypeForID(c.Username),
	}
}

func (p *PuppetLinux) handleSyncContact(ctx context.Context, session driver.AccountSession, sc driver.SyncContact) {
	if p.inventory == nil || sc.Username == "" {
		return
	}
	if !isChatroom(sc.Username) {
		prev, hadPrev := p.inventory.contact(sc.Username)
		p.inventory.upsertContact(sc)
		p.observed.touchContact(sc.Username, sc.Nickname)
		_ = p.DirtyPayload(schemas.PayloadTypeContact, sc.Username)
		if hadPrev && prev.Hydrated {
			p.Emit(schemas.PuppetEventNameDirty, &schemas.EventDirtyPayload{
				PayloadType: schemas.PayloadTypeContact,
				PayloadId:   sc.Username,
			})
		}
		return
	}

	prev, hadPrev := p.inventory.upsertRoomFromContact(sc)
	p.inventory.touchRoomSyncMod(sc.Username)
	p.observed.touchRoom(sc.Username, sc.Nickname)
	_ = p.DirtyPayload(schemas.PayloadTypeRoom, sc.Username)

	now := time.Now().Unix()
	actor := sc.ChatRoomOwner
	if actor == "" {
		actor = prev.Owner
	}
	if actor == "" {
		actor = p.SelfID()
	}
	if actor != "" {
		p.observed.touchContact(actor, "")
	}

	if hadPrev && prev.Topic != "" && sc.Nickname != "" && prev.Topic != sc.Nickname {
		p.Emit(schemas.PuppetEventNameRoomTopic, &schemas.EventRoomTopicPayload{
			RoomId:    sc.Username,
			OldTopic:  prev.Topic,
			NewTopic:  sc.Nickname,
			ChangerId: actor,
			Timestamp: now,
		})
	}

	if inv, ok := session.(driver.InventorySession); ok && len(prev.MemberIDs) > 0 {
		roster, err := inv.LookupRoom(ctx, sc.Username, prev.RosterVersion)
		if err == nil {
			oldMembers, newMembers := p.inventory.applyRoomRoster(roster)
			_ = p.DirtyPayload(schemas.PayloadTypeRoom, sc.Username)
			_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, sc.Username)
			for _, m := range newMembers {
				p.observed.touchContact(m, "")
			}
			if roster.Owner != "" {
				actor = roster.Owner
				p.observed.touchContact(actor, "")
			}
			if len(oldMembers) > 0 && len(newMembers) > 0 {
				added, removed := diffStringSets(oldMembers, newMembers)
				if len(added) > 0 {
					for _, id := range added {
						p.observed.touchContact(id, "")
					}
					p.Emit(schemas.PuppetEventNameRoomJoin, &schemas.EventRoomJoinPayload{
						RoomId:        sc.Username,
						InviteeIdList: added,
						InviterId:     actor,
						Timestamp:     now,
					})
				}
				if len(removed) > 0 {
					for _, id := range removed {
						p.observed.touchContact(id, "")
					}
					p.Emit(schemas.PuppetEventNameRoomLeave, &schemas.EventRoomLeavePayload{
						RoomId:        sc.Username,
						RemoveeIdList: removed,
						RemoverId:     actor,
						Timestamp:     now,
					})
				}
			}
		}
	}

	if len(prev.MemberIDs) > 0 {
		p.Emit(schemas.PuppetEventNameDirty, &schemas.EventDirtyPayload{
			PayloadType: schemas.PayloadTypeRoom,
			PayloadId:   sc.Username,
		})
	}
}

// HydrateContacts batch-fetches full ModContact metadata (nickname, remark,
// friend/star flags, chatroom topic/owner) for any IDs not yet hydrated in the
// online inventory cache. It uses InventorySession.LookupContacts in bounded
// chunks and persists progress to RuntimeStore so subsequent runs avoid extra
// RPCs. Returns the number of newly hydrated IDs.
func (p *PuppetLinux) HydrateContacts(ctx context.Context, ids []string) (int, error) {
	if p == nil || p.inventory == nil || len(ids) == 0 {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	inv, timeout, ok := p.inventorySession()
	if !ok {
		return 0, nil
	}
	pending := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if isChatroom(id) {
			if room, exists := p.inventory.room(id); exists && room.Topic != "" {
				continue
			}
		} else {
			if contact, exists := p.inventory.contact(id); exists && runtimeContactHasRichMetadata(contact) {
				continue
			}
		}
		pending = append(pending, id)
	}
	if len(pending) == 0 {
		return 0, nil
	}
	hydrated := 0
	for start := 0; start < len(pending); start += hydrateChunkSize {
		if err := ctx.Err(); err != nil {
			p.persistRuntimeState(context.Background())
			return hydrated, err
		}
		end := start + hydrateChunkSize
		if end > len(pending) {
			end = len(pending)
		}
		chunk := pending[start:end]
		callCtx := ctx
		var cancel context.CancelFunc
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			callCtx, cancel = context.WithTimeout(ctx, timeout*time.Duration(len(chunk)))
		}
		records, err := inv.LookupContacts(callCtx, chunk)
		if cancel != nil {
			cancel()
		}
		if err != nil {
			p.persistRuntimeState(context.Background())
			return hydrated, err
		}
		returned := make(map[string]struct{}, len(records))
		for _, rec := range records {
			returned[rec.Username] = struct{}{}
			if isChatroom(rec.Username) {
				p.inventory.upsertRoomFromContact(rec)
				_ = p.DirtyPayload(schemas.PayloadTypeRoom, rec.Username)
			} else {
				p.inventory.upsertContact(rec)
				_ = p.DirtyPayload(schemas.PayloadTypeContact, rec.Username)
			}
		}
		for _, id := range chunk {
			if _, ok := returned[id]; !ok && !isChatroom(id) {
				p.inventory.markContactHydrated(id)
			}
		}
		hydrated += len(chunk)
		p.persistRuntimeState(ctx)
	}
	return hydrated, nil
}

func (p *PuppetLinux) handleSyncDeletedContact(username string) {
	if p.inventory == nil || username == "" {
		return
	}
	if isChatroom(username) {
		prev, existed := p.inventory.room(username)
		self := p.SelfID()
		if existed && self != "" {
			remover := prev.Owner
			if remover == "" {
				remover = self
			}
			p.observed.touchContact(remover, "")
			p.observed.touchContact(self, "")
			p.observed.touchRoom(username, prev.Topic, self)
			p.Emit(schemas.PuppetEventNameRoomLeave, &schemas.EventRoomLeavePayload{
				RoomId:        username,
				RemoveeIdList: []string{self},
				RemoverId:     remover,
				Timestamp:     time.Now().Unix(),
			})
		}
		p.inventory.deleteRoom(username)
		p.overlay.recordRemoved(username)
		_ = p.DirtyPayload(schemas.PayloadTypeRoom, username)
		_ = p.DirtyPayload(schemas.PayloadTypeRoomMember, username)
		return
	}
	p.inventory.deleteContact(username)
	_ = p.DirtyPayload(schemas.PayloadTypeContact, username)
}

func diffStringSets(oldList, newList []string) (added, removed []string) {
	oldSet := make(map[string]struct{}, len(oldList))
	for _, s := range oldList {
		oldSet[s] = struct{}{}
	}
	newSet := make(map[string]struct{}, len(newList))
	for _, s := range newList {
		newSet[s] = struct{}{}
	}
	for _, s := range newList {
		if _, existed := oldSet[s]; !existed {
			added = append(added, s)
		}
	}
	for _, s := range oldList {
		if _, exists := newSet[s]; !exists {
			removed = append(removed, s)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func runtimeRoomHasRichMetadata(r driver.RuntimeRoom) bool {
	return r.Topic != "" || r.Owner != "" || len(r.MemberIDs) > 0 || r.HasAnnouncement
}

func runtimeContactHasRichMetadata(c driver.RuntimeContact) bool {
	return c.Hydrated || c.Nickname != "" || c.Remark != "" || c.Alias != "" ||
		c.LargeAvatarURL != "" || c.SmallAvatarURL != "" ||
		c.Province != "" || c.City != "" || c.Signature != "" || c.Friend || c.Star
}

// extractStatusNotifyRooms extracts ordered chatroom IDs from a WeChat
// AddMsg type 51 (StatusNotify) XML payload (for example op id="4" recent
// session lists carrying comma-separated usernames).
func extractStatusNotifyRooms(xmlText string) []string {
	if len(xmlText) == 0 || len(xmlText) > maxStatusNotifyBytes || !strings.Contains(xmlText, "@") {
		return nil
	}
	type statusOp struct {
		ID       string `xml:"id,attr"`
		Username string `xml:"username"`
	}
	type statusMsg struct {
		Op statusOp `xml:"op"`
	}
	var parsed statusMsg
	if err := xml.Unmarshal([]byte(xmlText), &parsed); err != nil {
		return nil
	}
	raw := strings.TrimSpace(parsed.Op.Username)
	if raw == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var rooms []string
	for _, part := range strings.Split(raw, ",") {
		id := strings.TrimSpace(part)
		if !isChatroom(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		rooms = append(rooms, id)
	}
	return rooms
}
