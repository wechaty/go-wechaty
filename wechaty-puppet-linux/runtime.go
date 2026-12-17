package puppetlinux

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func (p *PuppetLinux) sendSession() (driver.AccountSession, time.Duration, error) {
	p.mu.Lock()
	session := p.session
	timeout := p.opts.SendTimeout
	p.mu.Unlock()
	if session == nil {
		return nil, 0, ErrUnsupported
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return session, timeout, nil
}

func newIdempotencyKey() (string, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	return hex.EncodeToString(key), nil
}

type messageStore struct {
	mu    sync.Mutex
	byID  map[string]model.Message
	order []string
	seen  map[string]bool
	limit int
}

func newMessageStore(limit int) *messageStore {
	if limit <= 0 {
		limit = 10000
	}
	return &messageStore{
		byID:  make(map[string]model.Message),
		seen:  make(map[string]bool),
		limit: limit,
	}
}

func (s *messageStore) put(message model.Message, dedupe string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := message.ID.String()
	if _, exists := s.byID[id]; exists {
		return false
	}
	if dedupe != "" && s.seen[dedupe] {
		return false
	}
	if dedupe != "" {
		s.seen[dedupe] = true
	}
	s.byID[id] = message
	s.order = append(s.order, id)
	for len(s.order) > s.limit {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.byID, oldest)
	}
	return true
}

func (s *messageStore) get(id string) (model.Message, bool) {
	if s == nil {
		return model.Message{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	message, ok := s.byID[id]
	return message, ok
}

func (s *messageStore) list() []model.Message {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.Message, 0, len(s.order))
	for _, id := range s.order {
		if message, ok := s.byID[id]; ok {
			out = append(out, message)
		}
	}
	return out
}

func (s *messageStore) findByServer(peer, serverID string) (model.Message, bool) {
	if s == nil || peer == "" || serverID == "" {
		return model.Message{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.order {
		message, ok := s.byID[id]
		if !ok || message.Peer == nil || message.ServerID == nil {
			continue
		}
		if *message.Peer == peer && *message.ServerID == serverID {
			return message, true
		}
	}
	return model.Message{}, false
}

func (s *messageStore) clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID = make(map[string]model.Message)
	s.order = nil
	s.seen = make(map[string]bool)
}

func (p *PuppetLinux) startSync() {
	p.mu.Lock()
	if !p.started || p.session == nil || p.opts.DisableSync || p.syncCancel != nil {
		if p.syncCancel == nil && p.syncReady != nil {
			sig := p.syncReady
			p.syncReady = nil
			sig.close()
		}
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	if p.syncReady == nil {
		p.syncReady = newSyncReadySignal()
	}
	readySig := p.syncReady
	p.syncCancel = cancel
	p.syncDone = done
	session := p.session
	interval := p.opts.SyncInterval
	p.mu.Unlock()
	go p.syncLoop(ctx, session, interval, done, readySig)
}

const (
	initialSyncMaxPages = 8
	initialSyncBudget   = 20 * time.Second
	syncRPCTimeout      = 25 * time.Second
)

func (p *PuppetLinux) syncLoop(ctx context.Context, session driver.AccountSession, interval time.Duration, done chan struct{}, readySig *syncReadySignal) {
	defer close(done)
	defer readySig.close()
	p.bootstrapInventory(ctx, session)
	cursor := driver.SyncCursor{}
	saved, err := session.LoadSyncCursor(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		p.emitError(err)
	} else if len(saved) != 0 {
		cursor = saved
	}
	_, isInventory := session.(driver.InventorySession)
	catchupActive := len(saved) == 0 && isInventory
	heartbeatInterval := p.opts.HeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = 60 * time.Second
	}
	lastHeartbeat := time.Time{}
	backoff := time.Duration(0)
	initialSignaled := false
	var deferredEmit []string
	for {
		pages := 0
		maxPages := 100
		if !initialSignaled {
			maxPages = initialSyncMaxPages
		}
		passStart := time.Now()
		more := false
		for pages < maxPages {
			if ctx.Err() != nil {
				return
			}
			if keeper, ok := session.(driver.PushSession); ok {
				if err := keeper.Keepalive(ctx); err != nil && ctx.Err() == nil &&
					!errors.Is(err, driver.ErrSessionStopped) {
					p.emitError(err)
				}
			}
			rpcCtx, rpcCancel := context.WithTimeout(ctx, syncRPCTimeout)
			batch, err := session.Sync(rpcCtx, cursor)
			rpcCancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				p.emitError(err)
				var rejected *driver.ServiceRejected
				if errors.As(err, &rejected) {
					return
				}
				more = false
				break
			}
			for _, warning := range batch.Warnings {
				if warning != nil {
					p.emitError(warning)
				}
			}
			for _, contact := range batch.Contacts {
				p.handleSyncContact(ctx, session, contact)
			}
			for _, deleted := range batch.DeletedContacts {
				p.handleSyncDeletedContact(deleted)
			}
			shouldCollectEmit := !catchupActive
			var pageEmit []string
			for _, message := range batch.Messages {
				if id, ok := p.processSyncMessage(message, false); ok && shouldCollectEmit {
					if !initialSignaled {
						deferredEmit = append(deferredEmit, id)
					} else {
						pageEmit = append(pageEmit, id)
					}
				}
			}
			p.persistRuntimeState(ctx)
			if err := session.SaveSyncCursor(ctx, batch.Cursor); err != nil && ctx.Err() == nil {
				p.emitError(err)
			}
			cursor = batch.Cursor
			if time.Since(lastHeartbeat) >= heartbeatInterval {
				lastHeartbeat = time.Now()
				p.Emit(schemas.PuppetEventNameHeartbeat, &schemas.EventHeartbeatPayload{Data: "sync"})
			}
			if initialSignaled {
				for _, id := range pageEmit {
					if ctx.Err() != nil {
						return
					}
					p.Emit(schemas.PuppetEventNameMessage, &schemas.EventMessagePayload{MessageId: id})
				}
			}
			pages++
			more = batch.Continuation
			if !more {
				catchupActive = false
				break
			}
			if !initialSignaled && time.Since(passStart) >= initialSyncBudget {
				break
			}
		}
		if !initialSignaled {
			initialSignaled = true
			readySig.close()
			for _, id := range deferredEmit {
				if ctx.Err() != nil {
					return
				}
				p.Emit(schemas.PuppetEventNameMessage, &schemas.EventMessagePayload{MessageId: id})
			}
			deferredEmit = nil
			if more {
				continue
			}
		} else if more {
			continue
		}
		if !p.waitForSync(ctx, session, interval, &backoff) {
			return
		}
	}
}

// waitForSync blocks until the poll interval or a native notification. A
// notification wakes sync immediately; a notification-capable session that
// times out falls back to the normal poll cadence.
func (p *PuppetLinux) waitForSync(ctx context.Context, session driver.AccountSession, interval time.Duration, backoff *time.Duration) bool {
	if push, ok := session.(driver.PushSession); ok {
		waitCtx, cancel := context.WithTimeout(ctx, interval)
		_, _, err := push.PollPush(waitCtx)
		cancel()
		if ctx.Err() != nil {
			return false
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			p.emitError(err)
			if *backoff == 0 {
				*backoff = time.Second
			} else if *backoff < 60*time.Second {
				*backoff *= 2
				if *backoff > 60*time.Second {
					*backoff = 60 * time.Second
				}
			}
			wait := *backoff
			if wait < interval {
				wait = interval
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(wait):
			}
			return true
		}
		*backoff = 0
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(interval):
		return true
	}
}

// syncContentType keeps raw UTF-8 content when the message is displayed as text
// or parsed by the link, location, contact-card or recall readers.
func syncContentType(messageType int32) bool {
	return messageType == 1 || messageType == 37 || messageType == 42 || messageType == 48 ||
		messageType == 49 || messageType == 65 || messageType == 10002
}

func (p *PuppetLinux) handleSyncMessage(event driver.SyncMessage) {
	_, _ = p.processSyncMessage(event, true)
}

func (p *PuppetLinux) processSyncMessage(event driver.SyncMessage, emit bool) (string, bool) {
	if p.store == nil {
		return "", false
	}
	peer := event.Peer
	content := model.DecodedField{State: model.DecodeNull}
	if event.Text != nil && *event.Text != "" {
		text := *event.Text
		if (event.Type == 37 || event.Type == 65) && !event.Outgoing {
			p.rememberFriendRequest(event, text)
		}
		if event.Type == 10002 {
			text, peer = p.recallControlTarget(text, peer)
		}
		if syncContentType(event.Type) {
			content = model.DecodedField{Text: &text, State: model.DecodeUTF8}
		}
	}
	source := model.DecodedField{State: model.DecodeNull}
	if event.Source != "" {
		rawSource := event.Source
		source = model.DecodedField{Text: &rawSource, State: model.DecodeUTF8}
	}
	outgoing := event.Outgoing
	message := model.Message{
		ID:         model.MessageID{Database: "sync", Table: outboxTable(peer), LocalID: strconv.FormatUint(p.nextSyncSeq(), 10)},
		ServerID:   cloneString(event.ServerMessageID),
		Peer:       &peer,
		Sender:     cloneString(event.SenderID),
		Outgoing:   &outgoing,
		Type:       int64(event.Type),
		LocalType:  strconv.FormatInt(int64(event.Type), 10),
		CreateTime: event.CreatedAt.Unix(),
		Content:    content,
		Source:     source,
	}
	sender := ""
	if event.SenderID != nil {
		sender = *event.SenderID
	}
	if event.Type == 51 {
		baseTS := event.CreatedAt.Unix()
		if baseTS <= 0 {
			baseTS = time.Now().Unix()
		}
		if isChatroom(peer) {
			p.inventory.touchRoomActivity(peer, baseTS)
			p.observed.touchRoom(peer, "")
		}
		if event.Text != nil && *event.Text != "" {
			rooms := extractStatusNotifyRooms(*event.Text)
			for i, roomID := range rooms {
				ts := baseTS - int64(i)
				if ts < 1 {
					ts = 1
				}
				p.inventory.touchRoomActivity(roomID, ts)
				p.observed.touchRoom(roomID, "")
			}
		}
		return "", false
	}
	var mentions []string
	if isChatroom(peer) {
		mentions = parseMentionIDs(source)
		ts := event.CreatedAt.Unix()
		if ts <= 0 {
			ts = time.Now().Unix()
		}
		p.inventory.touchRoomActivity(peer, ts)
	}
	p.observeMessageEntities(peer, sender, mentions)
	if !p.store.put(message, event.DedupeKey) {
		return "", false
	}
	if event.Text != nil && *event.Text != "" && (event.Type == 3 || event.Type == 34 || event.Type == 43 || event.Type == 49) {
		p.mediaCache.putXML(message.ID.String(), *event.Text)
	}
	msgID := message.ID.String()
	if emit {
		p.Emit(schemas.PuppetEventNameMessage, &schemas.EventMessagePayload{MessageId: msgID})
	}
	return msgID, true
}

// MessageSendText submits one text message through the authenticated session.
func (p *PuppetLinux) MessageSendText(conversationID, text string, mentionIDList ...string) (string, error) {
	if conversationID == "" || text == "" {
		return "", errors.New("wechaty-puppet-linux: empty destination or text")
	}
	source, err := mentionSource(mentionIDList)
	if err != nil {
		return "", err
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", err
	}
	idempotencyKey, err := newIdempotencyKey()
	if err != nil {
		return "", err
	}
	createdAt := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := session.SendText(ctx, conversationID, text, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
		Source:         source,
	})
	if err != nil {
		if errors.Is(err, driver.ErrSessionStopped) {
			return "", err
		}
		var rejected *driver.ServiceRejected
		if errors.As(err, &rejected) {
			return "", err
		}
		return "", fmt.Errorf("%w: %v", ErrSendUncertain, err)
	}
	if !result.Accepted {
		return "", fmt.Errorf("text send rejected: outer=%d item=%s", result.OuterCode, itemCodeString(result.ItemCode))
	}
	if result.ServerMessageID == nil || !result.ReturnedDestinationMatches || !result.ReturnedClientIDMatches {
		return "", ErrSendUncertain
	}
	sender := p.SelfID()
	var senderPtr *string
	if sender != "" {
		senderPtr = &sender
	}
	peer := conversationID
	outgoing := true
	content := text
	sourceField := model.DecodedField{State: model.DecodeNull}
	if source != "" {
		srcCopy := source
		sourceField = model.DecodedField{Text: &srcCopy, State: model.DecodeUTF8}
	}
	seq := p.nextSyncSeq()
	message := model.Message{
		ID:         model.MessageID{Database: "outbox", Table: outboxTable(conversationID), LocalID: strconv.FormatUint(seq, 10)},
		ServerID:   cloneString(result.ServerMessageID),
		Peer:       &peer,
		Sender:     senderPtr,
		Outgoing:   &outgoing,
		Type:       1,
		LocalType:  "1",
		CreateTime: createdAt.Unix(),
		Content:    model.DecodedField{Text: &content, State: model.DecodeUTF8},
		Source:     sourceField,
	}
	p.observeMessageEntities(peer, sender, mentionIDList)
	if isChatroom(peer) {
		p.inventory.touchRoomActivity(peer, createdAt.Unix())
	}
	if p.store != nil {
		p.store.put(message, "")
	}
	p.recordOutboxRecall(message.ID.String(), peer, *result.ServerMessageID, seq, createdAt)
	return message.ID.String(), nil
}

const (
	maxMentionIDs     = 128
	maxMentionIDBytes = 256
)

func mentionSource(ids []string) (string, error) {
	if len(ids) == 0 {
		return "", nil
	}
	if len(ids) > maxMentionIDs {
		return "", ErrInvalidMention
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" || len(id) > maxMentionIDBytes || id == "notify@all" || !validMentionID(id) {
			return "", ErrInvalidMention
		}
		if _, exists := seen[id]; exists {
			return "", ErrInvalidMention
		}
		seen[id] = struct{}{}
	}
	return "<msgsource><atuserlist>" + strings.Join(ids, ",") +
		"</atuserlist><alnode><fr>1</fr></alnode></msgsource>", nil
}

func validMentionID(id string) bool {
	for i := 0; i < len(id); i++ {
		b := id[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '_' || b == '-' || b == '@' || b == '.' {
			continue
		}
		return false
	}
	return true
}

// MessageSearch searches both the NewSync/send store and the profile.
func (p *PuppetLinux) MessageSearch(query *schemas.MessageQueryFilter) ([]string, error) {
	if query == nil {
		query = &schemas.MessageQueryFilter{}
	}
	var ids []string
	seen := make(map[string]bool)
	add := func(message model.Message) {
		if !messageMatches(message, query) {
			return
		}
		id := message.ID.String()
		if seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if p.store != nil {
		for _, message := range p.store.list() {
			add(message)
		}
	}
	if p.profile != nil {
		chat := query.RoomId
		if chat == "" {
			chat = query.TalkerId
		}
		messages, err := p.profile.Messages(model.MessageQuery{
			Chat:  chat,
			Type:  int64(query.Type),
			Limit: 1000,
		})
		if err != nil {
			if !errors.Is(err, model.ErrUnavailable) {
				return nil, err
			}
		} else {
			for _, message := range messages {
				add(message)
			}
		}
	} else if len(ids) == 0 {
		return p.Puppet.MessageSearch(query)
	}
	return ids, nil
}

func messageMatches(message model.Message, query *schemas.MessageQueryFilter) bool {
	if query.Id != "" && message.ID.String() != query.Id {
		return false
	}
	if query.TalkerId != "" && (message.Sender == nil || *message.Sender != query.TalkerId) {
		return false
	}
	if query.RoomId != "" && (message.Peer == nil || *message.Peer != query.RoomId) {
		return false
	}
	if query.Text != "" && (message.Content.Text == nil || *message.Content.Text != query.Text) {
		return false
	}
	if query.TextRegExp != nil && (message.Content.Text == nil || !query.TextRegExp.MatchString(*message.Content.Text)) {
		return false
	}
	if query.Type != 0 && mapMessageTypeForMessage(message) != query.Type {
		return false
	}
	return true
}

func outboxTable(name string) string {
	sum := md5.Sum([]byte(name))
	return "Msg_" + hex.EncodeToString(sum[:])
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}

func itemCodeString(value *int32) string {
	if value == nil {
		return "none"
	}
	return strconv.FormatInt(int64(*value), 10)
}
