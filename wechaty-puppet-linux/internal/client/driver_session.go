package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/media"
)

// QRLogin adapts a LoginClient to driver.LoginService.
type QRLogin struct {
	client     *LoginClient
	deviceType string
	options    AccountOptions
}

var _ driver.LoginService = (*QRLogin)(nil)

// NewQRLogin creates a driver.LoginService backed by client. An empty
// deviceType selects the default desktop device profile.
func NewQRLogin(client *LoginClient, deviceType string, options AccountOptions) (*QRLogin, error) {
	if client == nil {
		return nil, errors.New("client: nil login client")
	}
	if deviceType == "" {
		deviceType = "UnifiedPCLinux x86_64"
	}
	return &QRLogin{client: client, deviceType: deviceType, options: options}, nil
}

// Start begins one QR login attempt.
func (l *QRLogin) Start(ctx context.Context, computerName string) (driver.LoginAttempt, error) {
	device, err := NewDeviceProfile(l.deviceType)
	if err != nil {
		return nil, err
	}
	attempt, err := l.client.StartQRLogin(ctx, device, computerName)
	if err != nil {
		return nil, err
	}
	return &qrLoginAttempt{client: l.client, attempt: attempt, options: l.options}, nil
}

type qrLoginAttempt struct {
	client  *LoginClient
	attempt *LoginAttempt
	options AccountOptions
}

var _ driver.LoginAttempt = (*qrLoginAttempt)(nil)

func (a *qrLoginAttempt) Challenge() driver.LoginChallenge {
	if a == nil || a.attempt == nil {
		return driver.LoginChallenge{}
	}
	return driver.LoginChallenge{
		QRCode:    append([]byte(nil), a.attempt.QRPNG...),
		ExpiresAt: time.Unix(int64(a.attempt.ExpiresAt), 0),
	}
}

func (a *qrLoginAttempt) Poll(ctx context.Context) (driver.LoginStatus, error) {
	status, err := a.client.PollLogin(ctx, a.attempt)
	return mapLoginStatus(status), err
}

func (a *qrLoginAttempt) Complete(ctx context.Context) (driver.AccountSession, error) {
	state, err := a.client.CompleteLogin(ctx, a.attempt)
	if err != nil {
		return nil, err
	}
	if err := state.Validate(); err != nil {
		state.Zero()
		return nil, err
	}
	session, err := NewSession(state, a.options)
	state.Zero()
	if err != nil {
		return nil, err
	}
	return session, nil
}

func (a *qrLoginAttempt) Close() {
	if a != nil && a.attempt != nil {
		a.attempt.Zero()
	}
}

func mapLoginStatus(status LoginStatus) driver.LoginStatus {
	switch status {
	case LoginPending:
		return driver.LoginPending
	case LoginScanned:
		return driver.LoginScanned
	case LoginApproved:
		return driver.LoginApproved
	case LoginExpired:
		return driver.LoginExpired
	case LoginCancelled:
		return driver.LoginCancelled
	case LoginRejected:
		return driver.LoginRejected
	case LoginCompleted:
		return driver.LoginCompleted
	default:
		return driver.LoginPending
	}
}

// Session exposes an authenticated AccountClient through the puppet/driver
// session interfaces (AccountSession, PushSession, InventorySession,
// MediaSession, and ExtendedSession).
type Session struct {
	client      *AccountClient
	ownUsername string
}

var (
	_ driver.AccountSession   = (*Session)(nil)
	_ driver.PushSession      = (*Session)(nil)
	_ driver.InventorySession = (*Session)(nil)
	_ driver.MediaSession     = (*Session)(nil)
	_ driver.ExtendedSession  = (*Session)(nil)
)

// NewSession validates state, clones it into a new AccountClient, and returns
// a driver session. state remains owned by the caller.
func NewSession(state *AccountState, options AccountOptions) (*Session, error) {
	if state == nil {
		return nil, errors.New("client: nil account state")
	}
	ownUsername := state.OwnUsername
	c, err := NewAccountClient(state, options)
	if err != nil {
		return nil, err
	}
	return &Session{client: c, ownUsername: ownUsername}, nil
}

func (s *Session) OwnUsername() string        { return s.ownUsername }
func (s *Session) ExportState() *AccountState { return s.client.ExportState() }
func (s *Session) Close() error               { return s.client.Close() }

func (s *Session) SendText(ctx context.Context, destination, content string, options driver.SendOptions) (driver.SendReceipt, error) {
	res, err := s.client.SendText(ctx, destination, content, SendTextOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
		Source:         options.Source,
	})
	if err != nil {
		return driver.SendReceipt{}, translateDriverError(err)
	}
	return mapSendReceipt(res), nil
}

func (s *Session) SendApp(ctx context.Context, destination, content string, options driver.SendOptions) (driver.AppSendReceipt, error) {
	res, err := s.client.SendApp(ctx, destination, content, SendAppOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
	})
	if err != nil {
		return driver.AppSendReceipt{}, translateDriverError(err)
	}
	return mapAppSendReceipt(res), nil
}

func (s *Session) SendFile(ctx context.Context, destination, fileName string, data []byte, options driver.SendOptions) (driver.FileSendReceipt, error) {
	res, err := s.client.SendFile(ctx, destination, fileName, data, SendAppOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
	})
	if err != nil {
		return driver.FileSendReceipt{}, translateDriverError(err)
	}
	return driver.FileSendReceipt{AppSendReceipt: mapAppSendReceipt(res.AppSendResult), Content: res.Content}, nil
}

func (s *Session) SendImage(ctx context.Context, destination, fileName string, data []byte, options driver.SendOptions) (driver.ImageSendReceipt, error) {
	res, err := s.client.SendImage(ctx, destination, fileName, data, SendAppOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
	})
	if err != nil {
		return driver.ImageSendReceipt{}, translateDriverError(err)
	}
	return driver.ImageSendReceipt{AppSendReceipt: mapAppSendReceipt(res.AppSendResult), Content: res.Content}, nil
}

func (s *Session) Recall(ctx context.Context, req driver.RecallRequest) (driver.RecallReceipt, error) {
	res, err := s.client.Recall(ctx, RecallOptions{
		PeerUsername:    req.PeerUsername,
		ServerMessageID: req.ServerMessageID,
		LocalID:         req.LocalID,
		CreateTime:      req.CreateTime,
	})
	if err != nil {
		return driver.RecallReceipt{}, translateDriverError(err)
	}
	return driver.RecallReceipt{Accepted: res.Accepted, ServiceCode: res.ServiceCode}, nil
}

func (s *Session) CreateRoom(ctx context.Context, members []string, name string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.CreateRoom(ctx, append([]string(nil), members...), name))
}

func (s *Session) AddRoomMembers(ctx context.Context, roomID string, members []string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.AddRoomMembers(ctx, roomID, append([]string(nil), members...)))
}

func (s *Session) RemoveRoomMembers(ctx context.Context, roomID string, members []string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.RemoveRoomMembers(ctx, roomID, append([]string(nil), members...)))
}

func (s *Session) RenameRoom(ctx context.Context, roomID, name string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.RenameRoom(ctx, roomID, name))
}

func (s *Session) LeaveRoom(ctx context.Context, roomID string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.LeaveRoom(ctx, roomID))
}

func (s *Session) ClearRoomAnnouncement(ctx context.Context, roomID string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.ClearRoomAnnouncement(ctx, roomID))
}

func (s *Session) SetRoomAnnouncement(ctx context.Context, roomID, text string) (driver.RoomMutationReceipt, error) {
	return mapRoomMutation(s.client.SetRoomAnnouncement(ctx, roomID, text))
}

func (s *Session) RoomQRCode(ctx context.Context, roomID string) (driver.RoomQRCodeResult, error) {
	res, err := s.client.RoomQRCode(ctx, roomID)
	if err != nil {
		return driver.RoomQRCodeResult{}, translateDriverError(err)
	}
	return driver.RoomQRCodeResult{Image: res.Image, URL: res.URL}, nil
}

func (s *Session) SearchFriend(ctx context.Context, query string) (driver.FriendSearchResult, error) {
	res, err := s.client.SearchFriend(ctx, query)
	if err != nil {
		return driver.FriendSearchResult{}, translateDriverError(err)
	}
	return driver.FriendSearchResult{Username: res.Username}, nil
}

func (s *Session) AddFriend(ctx context.Context, username, message string) error {
	err := s.client.AddFriend(ctx, username, message)
	if errors.Is(err, ErrFriendTicketMissing) {
		return driver.ErrFriendSearchRequired
	}
	return translateDriverError(err)
}

func (s *Session) AcceptFriend(ctx context.Context, username, ticket string, scene uint32) error {
	return translateDriverError(s.client.AcceptFriend(ctx, username, ticket, scene))
}

func (s *Session) SetContactAlias(ctx context.Context, contactID, alias string) (driver.ContactMutationReceipt, error) {
	res, err := s.client.SetContactAlias(ctx, contactID, alias)
	if errors.Is(err, ErrContactUnavailable) {
		return driver.ContactMutationReceipt{}, driver.ErrContactUnavailable
	}
	if err != nil {
		return driver.ContactMutationReceipt{}, translateDriverError(err)
	}
	return driver.ContactMutationReceipt{
		Accepted:    res.Accepted,
		ServiceCode: res.ServiceCode,
		Uncertain:   res.Uncertain,
	}, nil
}

func (s *Session) Sync(ctx context.Context, cursor driver.SyncCursor) (driver.SyncBatch, error) {
	batch, err := s.client.Sync(ctx, append([]byte(nil), cursor...))
	if err != nil {
		return driver.SyncBatch{}, translateDriverError(err)
	}
	return decodeSyncBatch(batch, s.ownUsername), nil
}

func decodeSyncBatch(batch SyncBatch, ownUsername string) driver.SyncBatch {
	out := driver.SyncBatch{
		Cursor:       append(driver.SyncCursor(nil), batch.Cursor...),
		Continuation: batch.Continuation,
	}
	for _, cmd := range batch.Commands {
		switch cmd.ID {
		case 2, 17:
			rec, err := DecodeModContact(cmd.Payload)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Errorf("client: decode mod-contact: %w", err))
				continue
			}
			out.Contacts = append(out.Contacts, mapContactRecord(rec))
		case 4:
			username, err := DecodeDelContact(cmd.Payload)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Errorf("client: decode del-contact: %w", err))
				continue
			}
			out.DeletedContacts = append(out.DeletedContacts, username)
		case 5:
			add, err := DecodeAddMessage(cmd.Payload, ownUsername)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Errorf("client: decode add-message: %w", err))
				continue
			}
			out.Messages = append(out.Messages, mapAddMessage(add))
		}
	}
	return out
}

func (s *Session) LoadSyncCursor(ctx context.Context) (driver.SyncCursor, error) {
	cursor, err := s.client.LoadSyncCursor(ctx)
	if err != nil {
		return nil, err
	}
	return append(driver.SyncCursor(nil), cursor...), nil
}

func (s *Session) SaveSyncCursor(ctx context.Context, cursor driver.SyncCursor) error {
	return s.client.SaveSyncCursor(ctx, append([]byte(nil), cursor...))
}

func (s *Session) Logout(ctx context.Context) error {
	res, err := s.client.Logout(ctx)
	if err != nil {
		return translateDriverError(err)
	}
	if !res.Accepted {
		return &driver.ServiceRejected{Service: "logout", Code: res.ServiceCode}
	}
	return nil
}

func (s *Session) PollPush(ctx context.Context) (driver.PushNotification, bool, error) {
	n, ok, err := s.client.PollPush(ctx)
	if err != nil {
		return driver.PushNotification{}, false, translateDriverError(err)
	}
	return driver.PushNotification{Command: n.Command, Selector: n.Selector}, ok, nil
}

func (s *Session) Keepalive(ctx context.Context) error {
	return translateDriverError(s.client.KeepalivePush(ctx))
}

// --- InventorySession ---

func (s *Session) InitContacts(ctx context.Context, contactSeq, roomSeq uint32) (driver.InitContactPage, error) {
	page, err := s.client.InitContacts(ctx, contactSeq, roomSeq)
	if err != nil {
		return driver.InitContactPage{}, translateDriverError(err)
	}
	return driver.InitContactPage{
		ContactSequence: page.ContactSequence,
		RoomSequence:    page.RoomSequence,
		More:            page.More,
		Usernames:       append([]string(nil), page.Usernames...),
	}, nil
}

func (s *Session) LookupContacts(ctx context.Context, usernames []string) ([]driver.SyncContact, error) {
	records, err := s.client.LookupContacts(ctx, usernames)
	if err != nil {
		return nil, translateDriverError(err)
	}
	out := make([]driver.SyncContact, 0, len(records))
	for _, rec := range records {
		out = append(out, mapContactRecord(rec))
	}
	return out, nil
}

func (s *Session) LookupRoom(ctx context.Context, roomID string, version uint32) (driver.RoomRoster, error) {
	roster, err := s.client.LookupRoom(ctx, roomID, version)
	if err != nil {
		return driver.RoomRoster{}, translateDriverError(err)
	}
	members := make([]driver.RoomMemberInfo, 0, len(roster.Members))
	for _, m := range roster.Members {
		members = append(members, driver.RoomMemberInfo{
			Username:        m.Username,
			Nickname:        m.Nickname,
			RoomDisplayName: m.RoomDisplayName,
			Flags:           m.Flags,
		})
	}
	return driver.RoomRoster{
		RoomID:           roster.RoomID,
		Version:          roster.Version,
		Members:          members,
		FullMemberIDs:    append([]string(nil), roster.FullMemberIDs...),
		HasFullMemberIDs: roster.HasFullMemberIDs,
		Owner:            roster.Owner,
		AdminIDs:         append([]string(nil), roster.AdminIDs...),
		HasAdminIDs:      roster.HasAdminIDs,
	}, nil
}

func (s *Session) GroupDetail(ctx context.Context, roomID string) (driver.GroupDetail, error) {
	d, err := s.client.GroupDetail(ctx, roomID)
	if err != nil {
		return driver.GroupDetail{}, translateDriverError(err)
	}
	return driver.GroupDetail{
		GroupID:      d.GroupID,
		Version:      d.Version,
		Announcement: d.Announcement,
		Editor:       d.Editor,
		PublishedAt:  d.PublishedAt,
	}, nil
}

func (s *Session) FetchAvatar(ctx context.Context, username, avatarURL string) (driver.AvatarData, error) {
	raw, mediaType, err := s.client.FetchAvatar(ctx, username, avatarURL)
	if err != nil {
		return driver.AvatarData{}, translateDriverError(err)
	}
	return driver.AvatarData{Bytes: raw, MediaType: mediaType}, nil
}

// --- MediaSession ---

func (s *Session) DownloadImage(ctx context.Context, messageXML string, quality model.ImageQuality) (model.CachedBytes, error) {
	meta, err := media.ParseImageMessageXML(messageXML)
	if err != nil {
		return model.CachedBytes{}, err
	}
	var candidates []media.DownloadDescriptor
	add := func(fileID string, key []byte, kind media.MediaKind, size uint64, md5 string) {
		if fileID == "" || len(key) != 16 {
			return
		}
		var exp *uint64
		if size > 0 {
			v := size
			exp = &v
		}
		candidates = append(candidates, media.DownloadDescriptor{
			FileID:        fileID,
			AESKey:        key,
			Kind:          kind,
			ExpectedBytes: exp,
			ExpectedMD5:   md5,
		})
	}
	switch quality {
	case model.ImageQualityThumbnail:
		add(meta.ThumbFileID, meta.ThumbAESKey, media.MediaThumbnail, meta.ThumbLength, "")
	case model.ImageQualityOriginal:
		add(meta.BigFileID, meta.AESKey, media.MediaOriginal, meta.HDLength, meta.MD5)
		add(meta.MidFileID, meta.AESKey, media.MediaStandard, meta.Length, "")
	default:
		add(meta.MidFileID, meta.AESKey, media.MediaStandard, meta.Length, "")
		add(meta.BigFileID, meta.AESKey, media.MediaOriginal, meta.HDLength, meta.MD5)
		add(meta.ThumbFileID, meta.ThumbAESKey, media.MediaThumbnail, meta.ThumbLength, "")
	}
	if len(candidates) == 0 {
		return model.CachedBytes{}, model.ErrImageQualityUnavailable
	}
	var lastErr error
	for _, desc := range candidates {
		got, err := s.client.DownloadMedia(ctx, desc)
		if err == nil {
			return model.CachedBytes{
				MediaType: detectDownloadedMediaType(got.Bytes, "image/jpeg"),
				SHA256:    got.SHA256,
				Bytes:     got.Bytes,
			}, nil
		}
		lastErr = translateDriverError(err)
	}
	return model.CachedBytes{}, lastErr
}

func (s *Session) DownloadFile(ctx context.Context, messageXML string) (model.CachedBytes, error) {
	meta, err := media.ParseFileMessageXML(messageXML)
	if err != nil {
		return model.CachedBytes{}, err
	}
	kind := media.MediaFile
	if meta.TotalLen > media.MaxTransferBytes {
		kind = media.MediaLargeFile
	}
	var exp *uint64
	if meta.TotalLen > 0 {
		v := meta.TotalLen
		exp = &v
	}
	got, err := s.client.DownloadMedia(ctx, media.DownloadDescriptor{
		FileID:        meta.FileID,
		AESKey:        meta.AESKey,
		Kind:          kind,
		ExpectedBytes: exp,
		ExpectedMD5:   meta.MD5,
		StrictSize:    meta.TotalLen > 0,
	})
	if err != nil {
		return model.CachedBytes{}, translateDriverError(err)
	}
	return model.CachedBytes{
		MediaType: detectDownloadedMediaType(got.Bytes, "application/octet-stream"),
		SHA256:    got.SHA256,
		Bytes:     got.Bytes,
		FileName:  meta.Title,
	}, nil
}

func (s *Session) DownloadVideo(ctx context.Context, messageXML string) (model.CachedBytes, error) {
	meta, err := media.ParseVideoMessageXML(messageXML)
	if err != nil {
		return model.CachedBytes{}, err
	}
	var exp *uint64
	if meta.Length > 0 {
		v := meta.Length
		exp = &v
	}
	got, err := s.client.DownloadMedia(ctx, media.DownloadDescriptor{
		FileID:        meta.FileID,
		AESKey:        meta.AESKey,
		Kind:          media.MediaVideo,
		ExpectedBytes: exp,
		ExpectedMD5:   meta.MD5,
	})
	if err != nil {
		return model.CachedBytes{}, translateDriverError(err)
	}
	return model.CachedBytes{
		MediaType: detectDownloadedMediaType(got.Bytes, "video/mp4"),
		SHA256:    got.SHA256,
		Bytes:     got.Bytes,
	}, nil
}

func (s *Session) DownloadVoice(ctx context.Context, serverMessageID, messageXML string) (model.CachedBytes, error) {
	meta, err := media.ParseVoiceMessageXML(messageXML)
	if err != nil {
		return model.CachedBytes{}, err
	}
	var serverID uint64
	if serverMessageID != "" {
		serverID, _ = strconv.ParseUint(serverMessageID, 10, 64)
	}
	var cdnDesc *media.DownloadDescriptor
	if meta.VoiceURL != "" && len(meta.AESKey) == 16 {
		var exp *uint64
		if meta.Length > 0 {
			v := uint64(meta.Length)
			exp = &v
		}
		cdnDesc = &media.DownloadDescriptor{
			FileID:        meta.VoiceURL,
			AESKey:        meta.AESKey,
			Kind:          media.MediaFile,
			ExpectedBytes: exp,
			Voice:         true,
		}
	}
	raw, err := s.client.DownloadVoice(ctx, serverID, meta.Length, cdnDesc)
	if err != nil {
		return model.CachedBytes{}, translateDriverError(err)
	}
	sum := sha256.Sum256(raw)
	var durationPtr *int64
	if meta.VoiceLength > 0 {
		v := int64(meta.VoiceLength)
		durationPtr = &v
	}
	return model.CachedBytes{
		MediaType:         "audio/silk",
		SHA256:            hex.EncodeToString(sum[:]),
		Bytes:             raw,
		VoiceLengthMillis: durationPtr,
	}, nil
}

func (s *Session) SendVideo(ctx context.Context, destination, fileName string, data []byte, options driver.SendOptions) (driver.VideoSendReceipt, error) {
	res, err := s.client.SendVideo(ctx, destination, fileName, data, SendVideoOptions{
		IdempotencyKey: options.IdempotencyKey,
	})
	if err != nil {
		return driver.VideoSendReceipt{}, translateDriverError(err)
	}
	return driver.VideoSendReceipt{AppSendReceipt: mapAppSendReceipt(res.AppSendResult), Content: res.Content}, nil
}

func (s *Session) SendVoice(ctx context.Context, destination string, silkBytes []byte, durationMS uint32, options driver.SendOptions) (driver.VoiceSendReceipt, error) {
	if options.IdempotencyKey == "" {
		return driver.VoiceSendReceipt{}, errors.New("idempotency key is required")
	}
	res, err := s.client.SendVoice(ctx, destination, silkBytes, durationMS, SendAppOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
	})
	if err != nil {
		return driver.VoiceSendReceipt{}, translateDriverError(err)
	}
	return driver.VoiceSendReceipt{
		AppSendReceipt: mapAppSendReceipt(res.AppSendResult),
		NeedsReview:    res.NeedsReview,
		Content:        res.Content,
	}, nil
}

// --- ExtendedSession ---

func (s *Session) SendContactCard(ctx context.Context, destination, contactID string, options driver.SendOptions) (driver.SendReceipt, string, error) {
	res, xmlStr, err := s.client.SendContactCard(ctx, destination, contactID, SendTextOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
		Source:         options.Source,
	})
	if err != nil {
		return driver.SendReceipt{}, "", translateDriverError(err)
	}
	return mapSendReceipt(res), xmlStr, nil
}

func (s *Session) SendLocation(ctx context.Context, destination string, loc driver.LocationInput, options driver.SendOptions) (driver.SendReceipt, string, error) {
	res, xmlStr, err := s.client.SendLocation(ctx, destination, loc.Latitude, loc.Longitude, loc.Name, loc.Address, loc.Scale, SendTextOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
		Source:         options.Source,
	})
	if err != nil {
		return driver.SendReceipt{}, "", translateDriverError(err)
	}
	return mapSendReceipt(res), xmlStr, nil
}

func (s *Session) ForwardAppMessage(ctx context.Context, destination, rawXML string, options driver.SendOptions) (driver.AppSendReceipt, string, error) {
	res, storedXML, err := s.client.ForwardAppMessage(ctx, destination, rawXML, SendAppOptions{
		IdempotencyKey: options.IdempotencyKey,
		CreatedAt:      unixTime32(options.CreatedAt),
	})
	if err != nil {
		return driver.AppSendReceipt{}, "", translateDriverError(err)
	}
	return mapAppSendReceipt(res), storedXML, nil
}

func (s *Session) ListContactLabels(ctx context.Context) ([]driver.ContactLabel, error) {
	labels, err := s.client.ListContactLabels(ctx)
	if err != nil {
		return nil, translateDriverError(err)
	}
	out := make([]driver.ContactLabel, 0, len(labels))
	for _, l := range labels {
		out = append(out, driver.ContactLabel{ID: l.ID, Name: l.Name})
	}
	return out, nil
}

func (s *Session) ContactLabelIDs(ctx context.Context, contactID string) ([]uint32, error) {
	ids, err := s.client.ContactLabelIDs(ctx, contactID)
	if err != nil {
		return nil, translateDriverError(err)
	}
	return ids, nil
}

func (s *Session) AddContactLabel(ctx context.Context, name string) (driver.ContactLabel, error) {
	created, err := s.client.AddContactLabels(ctx, []string{name})
	if err != nil {
		return driver.ContactLabel{}, translateDriverError(err)
	}
	if len(created) == 0 {
		return driver.ContactLabel{}, errors.New("contact label creation returned empty list")
	}
	return driver.ContactLabel{ID: created[0].ID, Name: created[0].Name}, nil
}

func (s *Session) DeleteContactLabel(ctx context.Context, labelID uint32) error {
	return translateDriverError(s.client.DeleteContactLabels(ctx, []uint32{labelID}))
}

func (s *Session) SetContactLabels(ctx context.Context, contactID string, labelIDs []uint32) error {
	return translateDriverError(s.client.SetContactLabels(ctx, contactID, labelIDs))
}

// --- helpers ---

func unixTime32(t time.Time) uint32 {
	if t.IsZero() || t.Unix() <= 0 {
		return 0
	}
	return uint32(t.Unix())
}

func mapSendReceipt(res TextSendResult) driver.SendReceipt {
	return driver.SendReceipt{
		Accepted:                   res.Accepted,
		OuterCode:                  res.OuterCode,
		ItemCode:                   cloneInt32(res.ItemCode),
		ServerMessageID:            cloneString(res.ServerMessageID),
		ReturnedDestinationMatches: res.ReturnedDestinationMatches,
		ReturnedClientIDMatches:    res.ReturnedClientIDMatches,
	}
}

func mapAppSendReceipt(res AppSendResult) driver.AppSendReceipt {
	return driver.AppSendReceipt{
		Accepted:        res.Accepted,
		ServiceCode:     res.ServiceCode,
		ServerMessageID: cloneString(res.ServerMessageID),
		ClientIDMatches: res.ClientIDMatches,
	}
}

func mapRoomMutation(res RoomMutationResult, err error) (driver.RoomMutationReceipt, error) {
	if err != nil {
		return driver.RoomMutationReceipt{}, translateDriverError(err)
	}
	return driver.RoomMutationReceipt{
		Accepted:    res.Accepted,
		ServiceCode: res.ServiceCode,
		RoomID:      res.RoomID,
		Uncertain:   res.Uncertain,
	}, nil
}

func mapContactRecord(rec ContactRecord) driver.SyncContact {
	return driver.SyncContact{
		Username:       rec.Username,
		Nickname:       rec.Nickname,
		Remark:         rec.Remark,
		Alias:          rec.Alias,
		LargeAvatarURL: rec.LargeAvatarURL,
		SmallAvatarURL: rec.SmallAvatarURL,
		Sex:            rec.Sex,
		BitMask:        rec.BitMask,
		BitVal:         rec.BitVal,
		Province:       rec.Province,
		City:           rec.City,
		Signature:      rec.Signature,
		ChatRoomOwner:  rec.ChatRoomOwner,
	}
}

func mapAddMessage(add *AddMessage) driver.SyncMessage {
	event := driver.SyncMessage{
		Peer:            add.Peer,
		SenderID:        cloneString(add.SenderID),
		Outgoing:        add.Outgoing,
		ServerMessageID: cloneString(add.ServerMessageID),
		Type:            add.MessageType,
		Text:            cloneString(add.ContentText),
		CreatedAt:       time.Unix(int64(add.CreatedAt), 0),
	}
	if len(add.MsgSource) > 0 && len(add.MsgSource) <= 256<<10 && utf8.Valid(add.MsgSource) {
		event.Source = string(add.MsgSource)
	}
	if add.ServerMessageID != nil {
		event.DedupeKey = "server:" + add.Peer + ":" + *add.ServerMessageID
	} else {
		sum := sha256.Sum256(add.Raw)
		event.DedupeKey = "raw:" + hex.EncodeToString(sum[:])
	}
	return event
}

func translateDriverError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrAccountStopped) {
		return driver.ErrSessionStopped
	}
	if errors.Is(err, ErrMediaUpload) {
		return fmt.Errorf("%w: %v", driver.ErrMediaUpload, err)
	}
	var rejected *ServiceRejected
	if errors.As(err, &rejected) {
		return &driver.ServiceRejected{Service: rejected.Service, Code: rejected.Code}
	}
	return err
}

func detectDownloadedMediaType(data []byte, fallback string) string {
	if len(data) == 0 {
		return fallback
	}
	if media.IsSILK(data) {
		return "audio/silk"
	}
	if mt, err := media.InspectVideoContainer(data); err == nil {
		return mt
	}
	detected := http.DetectContentType(data)
	if detected != "" && detected != "application/octet-stream" {
		return detected
	}
	return fallback
}

func cloneString(v *string) *string {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneInt32(v *int32) *int32 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
