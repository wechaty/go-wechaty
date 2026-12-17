package client

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/business"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/media"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// SendTextOptions describes one text submission. IdempotencyKey is required and
// is hashed into the native client message ID; it is not a server idempotency
// guarantee.
type SendTextOptions struct {
	IdempotencyKey string
	CreatedAt      uint32
	Source         string
}

// TextSendResult is one verified text-send receipt.
type TextSendResult struct {
	Accepted                   bool
	OuterCode                  int32
	ItemCode                   *int32
	ServerMessageID            *string
	ReturnedDestinationMatches bool
	ReturnedClientIDMatches    bool
}

// LogoutResult is one verified CGI 282 logout reply. Acceptance does not
// establish saved-device revocation or removal from the phone's device list.
type LogoutResult struct {
	Accepted    bool
	ServiceCode int32
}

// SendAppOptions describes one app-message submission. IdempotencyKey is the
// native client ID string and is not a server idempotency guarantee.
type SendAppOptions struct {
	IdempotencyKey string
	CreatedAt      uint32
}

// AppSendResult is one verified CGI 222 app-message send reply.
type AppSendResult struct {
	Accepted        bool
	ServiceCode     int32
	ServerMessageID *string
	ClientIDMatches bool
}

// ErrMediaUpload reports a pre-submission CDN configuration, upload or XML
// failure other than a typed CDN rejection. The message was not submitted and
// retrying is safe.
var ErrMediaUpload = errors.New("media upload failed")

// FileSendResult is one file-send reply plus its local metadata XML.
type FileSendResult struct {
	AppSendResult
	Content string
}

// ImageSendResult is one image-send reply plus its local metadata XML.
type ImageSendResult struct {
	AppSendResult
	Content string
}

type mediaUploader interface {
	Upload(context.Context, *media.PreparedUpload) (media.UploadedFile, error)
	UploadImage(context.Context, *media.PreparedImage) (media.UploadedImage, error)
}

type mediaFactoryFunc func(wire.CDNConfig, time.Duration) (mediaUploader, error)

// RecallOptions is one exact own-message recall target.
type RecallOptions struct {
	PeerUsername    string
	ServerMessageID string
	LocalID         uint32
	CreateTime      uint32
}

// RecallResult is one verified CGI 594 message-recall reply.
type RecallResult struct {
	Accepted    bool
	ServiceCode int32
}

// ErrFriendTicketMissing reports an add attempt without a matching, unexpired
// discovery ticket from SearchFriend.
var ErrFriendTicketMissing = errors.New("friend search ticket is missing or expired")

// FriendSearchResult is one discovery match. The private ticket stays inside
// AccountClient and is never returned.
type FriendSearchResult struct {
	Username string
}

// ErrContactUnavailable reports a contact lookup slot the service marked
// unavailable.
var ErrContactUnavailable = wire.ErrContactUnavailable

// CDNLocation carries safe CDN routing region identifiers from CGI 379.
type CDNLocation struct {
	Province uint32
	City     uint32
	ISP      uint32
}

// CDNConfig is one validated native CDN bootstrap configuration. AuthKey is
// secret account material and must not be logged.
type CDNConfig struct {
	Version       uint32
	UIN           uint32
	ClientVersion uint32
	ClientOSType  string
	AuthKey       []byte
	ServerIPs     []string
	FrontID       uint32
	Location      *CDNLocation
}

// ContactMutationResult is one verified contact write reply.
type ContactMutationResult struct {
	Accepted    bool
	ServiceCode int32
	Uncertain   bool
}

// RoomMutationResult is one verified group create/add/remove reply.
type RoomMutationResult struct {
	Accepted    bool
	ServiceCode int32
	RoomID      string
	Uncertain   bool
}

// SyncCommand is one NewSync command.
type SyncCommand struct {
	ID      int32
	Payload []byte
}

// SyncBatch is one NewSync page.
type SyncBatch struct {
	Code         int32
	Flags        uint32
	Cursor       []byte
	Commands     []SyncCommand
	Continuation bool
}

// AccountOptions configures the authenticated account runtime. ClientOptions
// supplies transport, pin and timeout settings; SyncStore optionally persists
// one encrypted NewSync cursor per account.
type AccountOptions struct {
	ClientOptions
	SyncStore SyncCursorStore
}

// AddMessage is one decoded AddMsg command.
type AddMessage struct {
	From            string
	To              string
	Peer            string
	SenderID        *string
	Outgoing        bool
	ServerMessageID *string
	Numbered1       int32
	MessageType     int32
	Content         []byte
	ContentText     *string
	Numbered6       uint32
	Numbered7       uint32
	InlineData      []byte
	CreatedAt       uint32
	MsgSource       []byte
	Opaque11        []byte
	Numbered13      *uint32
	Raw             []byte
}

type accountRPCFunc func(ctx context.Context, cgi uint16, path string, request []byte) ([]byte, error)

// AccountClient performs authenticated native account requests. It serializes
// requests, updates the accepted cookie, and reuses a short-link ticket until
// it expires. It does not retry sends.
type AccountClient struct {
	mu sync.Mutex

	state         AccountState
	mmtlsOpts     mmtls.Options
	store         SyncCursorStore
	short         *mmtls.ShortSession
	issued        time.Time
	rpc           accountRPCFunc
	push          *PushConnection
	pushOpener    pushOpener
	mediaFactory  mediaFactoryFunc
	friendTickets map[string]friendTicket
	stopped       bool
}

type friendTicket struct {
	ticket  string
	scene   uint32
	fetched time.Time
}

const (
	friendTicketTTL  = 10 * time.Minute
	maxFriendTickets = 64
)

// NewAccountClient validates state and options and clones the account material.
func NewAccountClient(state *AccountState, opts AccountOptions) (*AccountClient, error) {
	if state == nil {
		return nil, errors.New("nil account state")
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	_, mmtlsOpts, err := normalizeClientOptions(opts.ClientOptions)
	if err != nil {
		return nil, err
	}
	c := &AccountClient{
		state:         *cloneAccountState(state),
		mmtlsOpts:     mmtlsOpts,
		store:         opts.SyncStore,
		friendTickets: make(map[string]friendTicket),
	}
	c.rpc = c.authenticatedRPC
	c.pushOpener = func(ctx context.Context, host string, options mmtls.Options) (pushTransport, error) {
		return mmtls.Connect(ctx, host, options)
	}
	c.mediaFactory = func(config wire.CDNConfig, timeout time.Duration) (mediaUploader, error) {
		return media.NewCDNClient(config, timeout)
	}
	return c, nil
}

// ExportState returns a deep copy of the current credentials. It remains
// available after Logout until Close, but further account requests are fenced.
// Treat it as secret and persist only in an authenticated vault.
func (c *AccountClient) ExportState() *AccountState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneAccountState(&c.state)
}

// Zero overwrites account credentials, fences further account requests and
// drops the cached short-link ticket and notification transport.
func (c *AccountClient) Zero() {
	c.mu.Lock()
	c.stopped = true
	push := c.push
	c.push = nil
	c.friendTickets = make(map[string]friendTicket)
	c.state.Zero()
	c.invalidateShortLocked()
	c.mu.Unlock()
	if push != nil {
		_ = push.Close()
	}
}

// Close is an alias for Zero; there are no background resources to join.
func (c *AccountClient) Close() error {
	c.Zero()
	return nil
}

// SendText submits one text message without retry.
func (c *AccountClient) SendText(ctx context.Context, destination, content string, opts SendTextOptions) (TextSendResult, error) {
	if destination == "" || content == "" {
		return TextSendResult{}, ErrInvalidQuery
	}
	if opts.IdempotencyKey == "" {
		return TextSendResult{}, errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	clientID := wire.ClientMessageID([]byte(opts.IdempotencyKey))
	if clientID == 0 {
		return TextSendResult{}, errors.New("unsupported idempotency key")
	}
	request, err := wire.TextSendRequest(destination, content, createdAt, clientID, opts.Source)
	if err != nil {
		return TextSendResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return TextSendResult{}, ErrAccountStopped
	}
	reply, err := c.rpc(ctx, 522, "/cgi-bin/micromsg-bin/newsendmsg", request)
	if err != nil {
		return TextSendResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeTextSend(reply, destination, clientID)
	if err != nil {
		return TextSendResult{}, translateAccountError(err)
	}
	return convertTextSendResult(result), nil
}

// SendApp submits one pre-rendered app message without retry.
func (c *AccountClient) SendApp(ctx context.Context, destination, content string, opts SendAppOptions) (AppSendResult, error) {
	if opts.IdempotencyKey == "" {
		return AppSendResult{}, errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return AppSendResult{}, ErrAccountStopped
	}
	request, err := wire.AppSendRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		destination, content, opts.IdempotencyKey, createdAt)
	if err != nil {
		return AppSendResult{}, err
	}
	reply, err := c.rpc(ctx, 222, "/cgi-bin/micromsg-bin/sendappmsg", request)
	if err != nil {
		return AppSendResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeAppSend(reply, opts.IdempotencyKey)
	if err != nil {
		return AppSendResult{}, translateAccountError(err)
	}
	return convertAppSendResult(result), nil
}

// SearchFriend performs one direct WeChat-ID discovery and caches the private
// verification ticket in memory for a later AddFriend.
func (c *AccountClient) SearchFriend(ctx context.Context, query string) (FriendSearchResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return FriendSearchResult{}, ErrAccountStopped
	}
	request, err := wire.FriendSearchRequest(&c.state.Device, c.state.UIN, query)
	if err != nil {
		return FriendSearchResult{}, err
	}
	reply, err := c.rpc(ctx, 106, "/cgi-bin/micromsg-bin/searchcontact", request)
	if err != nil {
		return FriendSearchResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeFriendSearch(reply)
	if err != nil {
		return FriendSearchResult{}, translateAccountError(err)
	}
	c.rememberFriendTicketLocked(result, time.Now())
	return FriendSearchResult{Username: result.Username}, nil
}

// AddFriend submits one verification request using a previously cached search
// ticket. It never retries.
func (c *AccountClient) AddFriend(ctx context.Context, username, message string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ErrAccountStopped
	}
	ticket, ok := c.friendTicketLocked(username, time.Now())
	if !ok {
		return ErrFriendTicketMissing
	}
	request, err := wire.FriendAddRequest(&c.state.Device, c.state.UIN,
		username, ticket.ticket, message, ticket.scene)
	if err != nil {
		return err
	}
	reply, err := c.rpc(ctx, 137, "/cgi-bin/micromsg-bin/verifyuser", request)
	if err != nil {
		return translateAccountError(err)
	}
	if err := wire.DecodeFriendAdd(reply); err != nil {
		return translateAccountError(err)
	}
	return nil
}

// AcceptFriend accepts one incoming verification ticket and never retries.
func (c *AccountClient) AcceptFriend(ctx context.Context, username, ticket string, scene uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ErrAccountStopped
	}
	request, err := wire.AcceptFriendRequest(&c.state.Device, c.state.UIN, username, ticket, scene)
	if err != nil {
		return err
	}
	reply, err := c.rpc(ctx, 137, "/cgi-bin/micromsg-bin/verifyuser", request)
	if err != nil {
		return translateAccountError(err)
	}
	if err := wire.DecodeFriendAdd(reply); err != nil {
		return translateAccountError(err)
	}
	return nil
}

func (c *AccountClient) rememberFriendTicketLocked(result wire.FriendSearchResult, now time.Time) {
	if c.friendTickets == nil {
		c.friendTickets = make(map[string]friendTicket)
	}
	if result.Ticket == "" {
		delete(c.friendTickets, result.Username)
		return
	}
	for username, ticket := range c.friendTickets {
		if now.Sub(ticket.fetched) > friendTicketTTL {
			delete(c.friendTickets, username)
		}
	}
	if len(c.friendTickets) >= maxFriendTickets {
		oldestName := ""
		var oldest time.Time
		for username, ticket := range c.friendTickets {
			if oldestName == "" || ticket.fetched.Before(oldest) {
				oldestName, oldest = username, ticket.fetched
			}
		}
		delete(c.friendTickets, oldestName)
	}
	c.friendTickets[result.Username] = friendTicket{
		ticket:  result.Ticket,
		scene:   result.Scene,
		fetched: now,
	}
}

func (c *AccountClient) friendTicketLocked(username string, now time.Time) (friendTicket, bool) {
	ticket, ok := c.friendTickets[username]
	if !ok {
		return friendTicket{}, false
	}
	if now.Sub(ticket.fetched) > friendTicketTTL {
		delete(c.friendTickets, username)
		return friendTicket{}, false
	}
	return ticket, true
}

// SetContactAlias writes one personal remark from a fresh raw contact snapshot.
func (c *AccountClient) SetContactAlias(ctx context.Context, contactID, alias string) (ContactMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ContactMutationResult{}, ErrAccountStopped
	}
	if err := wire.ValidateContactTarget(contactID); err != nil {
		return ContactMutationResult{}, err
	}
	if err := wire.ValidateContactRemark(alias); err != nil {
		return ContactMutationResult{}, err
	}
	lookup, err := wire.ContactLookupRequest(&c.state.Device, c.state.UIN, contactID)
	if err != nil {
		return ContactMutationResult{}, err
	}
	reply, err := c.rpc(ctx, 182, "/cgi-bin/micromsg-bin/getcontact", lookup)
	if err != nil {
		return ContactMutationResult{}, translateAccountError(err)
	}
	record, err := wire.DecodeContactLookup(reply, contactID)
	if err != nil {
		return ContactMutationResult{}, err
	}
	request, err := wire.ContactRemarkRequest(record, alias)
	if err != nil {
		return ContactMutationResult{}, err
	}
	reply, err = c.rpc(ctx, 681, "/cgi-bin/micromsg-bin/oplog", request)
	if err != nil {
		return ContactMutationResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeRoomOplog(reply)
	if err != nil {
		return ContactMutationResult{}, translateAccountError(err)
	}
	return ContactMutationResult{
		Accepted:    result.Accepted,
		ServiceCode: result.ServiceCode,
		Uncertain:   result.Uncertain,
	}, nil
}

// Recall submits one exact own-message recall without retry.
func (c *AccountClient) Recall(ctx context.Context, opts RecallOptions) (RecallResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RecallResult{}, ErrAccountStopped
	}
	request, err := wire.RecallRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		opts.PeerUsername, opts.ServerMessageID, opts.LocalID, opts.CreateTime)
	if err != nil {
		return RecallResult{}, err
	}
	reply, err := c.rpc(ctx, 594, "/cgi-bin/micromsg-bin/revokemsg", request)
	if err != nil {
		return RecallResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeRecall(reply)
	if err != nil {
		return RecallResult{}, translateAccountError(err)
	}
	return RecallResult{Accepted: result.Accepted, ServiceCode: result.ServiceCode}, nil
}

// CDNConfig fetches one validated native CDN bootstrap configuration.
func (c *AccountClient) CDNConfig(ctx context.Context) (CDNConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return CDNConfig{}, ErrAccountStopped
	}
	request, err := wire.CDNConfigRequest(&c.state.Device, c.state.UIN)
	if err != nil {
		return CDNConfig{}, err
	}
	reply, err := c.rpc(ctx, 379, "/cgi-bin/micromsg-bin/getcdndns", request)
	if err != nil {
		return CDNConfig{}, translateAccountError(err)
	}
	config, err := wire.DecodeCDNConfig(reply, c.state.UIN, c.state.Device.ClientVersion, c.state.Device.DeviceType)
	if err != nil {
		return CDNConfig{}, translateAccountError(err)
	}
	return CDNConfig{
		Version:       config.Version,
		UIN:           config.UIN,
		ClientVersion: config.ClientVersion,
		ClientOSType:  config.ClientOSType,
		AuthKey:       append([]byte(nil), config.AuthKey...),
		ServerIPs:     append([]string(nil), config.ServerIPs...),
	}, nil
}

// ClearRoomAnnouncement clears one group announcement and never retries.
func (c *AccountClient) ClearRoomAnnouncement(ctx context.Context, roomID string) (RoomMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomMutationResult{}, ErrAccountStopped
	}
	request, err := wire.RoomClearAnnouncementRequest(&c.state.Device, c.state.UIN,
		c.state.OwnUsername, roomID)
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

// CreateRoom creates one group and never retries.
func (c *AccountClient) CreateRoom(ctx context.Context, members []string, name string) (RoomMutationResult, error) {
	return c.mutateRoom(ctx, wire.RoomCreate, "", name, members)
}

// AddRoomMembers adds members to one group and never retries.
func (c *AccountClient) AddRoomMembers(ctx context.Context, roomID string, members []string) (RoomMutationResult, error) {
	return c.mutateRoom(ctx, wire.RoomAddMembers, roomID, "", members)
}

// RemoveRoomMembers removes members from one group and never retries.
func (c *AccountClient) RemoveRoomMembers(ctx context.Context, roomID string, members []string) (RoomMutationResult, error) {
	return c.mutateRoom(ctx, wire.RoomRemoveMembers, roomID, "", members)
}

// RenameRoom renames one group and never retries.
func (c *AccountClient) RenameRoom(ctx context.Context, roomID, name string) (RoomMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomMutationResult{}, ErrAccountStopped
	}
	request, err := wire.RoomRenameRequest(c.state.OwnUsername, roomID, name)
	if err != nil {
		return RoomMutationResult{}, err
	}
	reply, err := c.rpc(ctx, 681, "/cgi-bin/micromsg-bin/oplog", request)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeRoomOplog(reply)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	return convertRoomMutation(result), nil
}

// LeaveRoom submits the ordered group quit steps and never retries. A definite
// cleanup rejection does not prevent the final quit attempt.
func (c *AccountClient) LeaveRoom(ctx context.Context, roomID string) (RoomMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomMutationResult{}, ErrAccountStopped
	}
	requests, err := wire.RoomLeaveRequests(c.state.OwnUsername, roomID)
	if err != nil {
		return RoomMutationResult{}, err
	}
	for index, request := range requests {
		reply, err := c.rpc(ctx, 681, "/cgi-bin/micromsg-bin/oplog", request)
		if err != nil {
			return RoomMutationResult{}, translateAccountError(err)
		}
		result, err := wire.DecodeRoomOplog(reply)
		if err != nil {
			return RoomMutationResult{}, translateAccountError(err)
		}
		if result.Uncertain {
			return convertRoomMutation(result), nil
		}
		if index < len(requests)-1 {
			continue
		}
		return convertRoomMutation(result), nil
	}
	return RoomMutationResult{}, errors.New("empty room leave sequence")
}

func (c *AccountClient) mutateRoom(ctx context.Context, kind wire.RoomMutationKind, roomID, name string, members []string) (RoomMutationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomMutationResult{}, ErrAccountStopped
	}
	request, err := wire.RoomMutationRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		kind, roomID, name, members)
	if err != nil {
		return RoomMutationResult{}, err
	}
	var cgi uint16
	var path string
	switch kind {
	case wire.RoomCreate:
		cgi, path = 119, "/cgi-bin/micromsg-bin/createchatroom"
	case wire.RoomAddMembers:
		cgi, path = 120, "/cgi-bin/micromsg-bin/addchatroommember"
	case wire.RoomRemoveMembers:
		cgi, path = 179, "/cgi-bin/micromsg-bin/delchatroommember"
	default:
		return RoomMutationResult{}, errors.New("invalid room mutation")
	}
	reply, err := c.rpc(ctx, cgi, path, request)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeRoomMutation(reply, kind, members)
	if err != nil {
		return RoomMutationResult{}, translateAccountError(err)
	}
	return convertRoomMutation(result), nil
}

func convertRoomMutation(result wire.RoomMutationResult) RoomMutationResult {
	return RoomMutationResult{
		Accepted:    result.Accepted,
		ServiceCode: result.ServiceCode,
		RoomID:      result.RoomID,
		Uncertain:   result.Uncertain,
	}
}

// SendFile uploads one ordinary file through the CDN and submits it once as a
// subtype-6 app message. CDN/upload failures happen before submission and are
// reported as ErrMediaUpload; transport failures after submission are uncertain.
func (c *AccountClient) SendFile(ctx context.Context, destination, fileName string, data []byte, opts SendAppOptions) (FileSendResult, error) {
	if len(data) > media.MaxNativeUploadBytes {
		return c.SendLargeFile(ctx, destination, fileName, data, opts)
	}
	if opts.IdempotencyKey == "" {
		return FileSendResult{}, errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return FileSendResult{}, ErrAccountStopped
	}
	sender := c.state.OwnUsername
	c.mu.Unlock()
	prepared, err := media.NewPreparedUpload(data, fileName, destination)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	config, err := c.CDNConfig(ctx)
	if err != nil {
		if errors.Is(err, ErrAccountStopped) || isServiceRejected(err) {
			return FileSendResult{}, err
		}
		return FileSendResult{}, wrapMediaUpload(err)
	}
	uploader, err := c.mediaFactory(wire.CDNConfig{
		Version:       config.Version,
		UIN:           config.UIN,
		ClientVersion: config.ClientVersion,
		ClientOSType:  config.ClientOSType,
		AuthKey:       config.AuthKey,
		ServerIPs:     config.ServerIPs,
	}, 20*time.Second)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	uploaded, err := uploader.Upload(ctx, prepared)
	if err != nil {
		return FileSendResult{}, classifyUploadError(err)
	}
	content, err := media.FileXML(sender, prepared, uploaded)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return FileSendResult{}, ErrAccountStopped
	}
	request, err := wire.FileSendRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		destination, content, opts.IdempotencyKey, prepared.MD5, createdAt)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	reply, err := c.rpc(ctx, 222, "/cgi-bin/micromsg-bin/sendappmsg", request)
	if err != nil {
		return FileSendResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeAppSend(reply, opts.IdempotencyKey)
	if err != nil {
		return FileSendResult{}, translateAccountError(err)
	}
	return FileSendResult{
		AppSendResult: convertAppSendResult(result),
		Content:       content,
	}, nil
}

// SendImage encodes, uploads and submits one JPEG/PNG/GIF image as a type-3
// message. CDN/upload failures happen before submission and are reported as
// ErrMediaUpload; transport failures after submission are uncertain. CreatedAt
// is not part of the native image request and is ignored.
func (c *AccountClient) SendImage(ctx context.Context, destination, fileName string, data []byte, opts SendAppOptions) (ImageSendResult, error) {
	if opts.IdempotencyKey == "" {
		return ImageSendResult{}, errors.New("idempotency key is required")
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return ImageSendResult{}, ErrAccountStopped
	}
	c.mu.Unlock()
	prepared, err := media.NewPreparedImage(data, fileName, destination)
	if err != nil {
		return ImageSendResult{}, wrapMediaUpload(err)
	}
	config, err := c.CDNConfig(ctx)
	if err != nil {
		if errors.Is(err, ErrAccountStopped) || isServiceRejected(err) {
			return ImageSendResult{}, err
		}
		return ImageSendResult{}, wrapMediaUpload(err)
	}
	uploader, err := c.mediaFactory(wire.CDNConfig{
		Version:       config.Version,
		UIN:           config.UIN,
		ClientVersion: config.ClientVersion,
		ClientOSType:  config.ClientOSType,
		AuthKey:       config.AuthKey,
		ServerIPs:     config.ServerIPs,
	}, 20*time.Second)
	if err != nil {
		return ImageSendResult{}, wrapMediaUpload(err)
	}
	uploaded, err := uploader.UploadImage(ctx, prepared)
	if err != nil {
		return ImageSendResult{}, classifyUploadError(err)
	}
	content, err := media.ImageXML(prepared, uploaded)
	if err != nil {
		return ImageSendResult{}, wrapMediaUpload(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ImageSendResult{}, ErrAccountStopped
	}
	request, err := wire.ImageSendRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		destination, opts.IdempotencyKey, prepared.Primary.AESKey, uploaded.StandardMD5,
		uploaded.StandardBytes, uploaded.ThumbnailBytes, uploaded.ThumbnailWidth,
		uploaded.ThumbnailHeight, uploaded.FileID)
	if err != nil {
		return ImageSendResult{}, wrapMediaUpload(err)
	}
	reply, err := c.rpc(ctx, 110, "/cgi-bin/micromsg-bin/uploadmsgimg", request)
	if err != nil {
		return ImageSendResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeImageSend(reply, opts.IdempotencyKey, c.state.OwnUsername, destination)
	if err != nil {
		return ImageSendResult{}, translateAccountError(err)
	}
	return ImageSendResult{
		AppSendResult: convertAppSendResult(result),
		Content:       content,
	}, nil
}

func classifyUploadError(err error) error {
	var rejected *media.ServiceRejected
	if errors.As(err, &rejected) && rejected.Code >= math.MinInt32 && rejected.Code <= math.MaxInt32 {
		return &ServiceRejected{Service: "cdn", Code: int32(rejected.Code)}
	}
	return wrapMediaUpload(err)
}

type mediaUploadError struct {
	cause error
}

func (e mediaUploadError) Error() string {
	if e.cause == nil {
		return ErrMediaUpload.Error()
	}
	return ErrMediaUpload.Error() + ": " + e.cause.Error()
}

func (e mediaUploadError) Is(target error) bool {
	return target == ErrMediaUpload
}

func (e mediaUploadError) Unwrap() error {
	return e.cause
}

func wrapMediaUpload(err error) error {
	return mediaUploadError{cause: err}
}

func isServiceRejected(err error) bool {
	var rejected *ServiceRejected
	return errors.As(err, &rejected)
}

func convertAppSendResult(result wire.AppSendResult) AppSendResult {
	return AppSendResult{
		Accepted:        result.Accepted,
		ServiceCode:     result.ServiceCode,
		ServerMessageID: cloneStringPtr(result.ServerMessageID),
		ClientIDMatches: result.ClientIDMatches,
	}
}

// Logout submits one authenticated logout without renewal or retry and fences
// further account requests. A transport error after submission is an unknown
// outcome. Acceptance does not establish saved-device revocation.
func (c *AccountClient) Logout(ctx context.Context) (LogoutResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return LogoutResult{}, ErrAccountStopped
	}
	request, err := wire.LogoutRequest(&c.state.Device, c.state.UIN)
	if err != nil {
		return LogoutResult{}, err
	}
	c.stopped = true
	c.friendTickets = make(map[string]friendTicket)
	push := c.push
	c.push = nil
	if push != nil {
		_ = push.Close()
	}
	defer c.invalidateShortLocked()
	if err := ctx.Err(); err != nil {
		return LogoutResult{}, err
	}
	reply, err := c.rpc(ctx, 282, "/cgi-bin/micromsg-bin/logout", request)
	if err != nil {
		return LogoutResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeLogout(reply)
	if err != nil {
		return LogoutResult{}, translateAccountError(err)
	}
	return LogoutResult{Accepted: result.Accepted, ServiceCode: result.ServiceCode}, nil
}

// PollPush waits for one long-link notification. A context deadline without a
// notification returns ok=false and no error. Account RPC remains on the short
// link; notifications are intended as sync wake-ups.
func (c *AccountClient) PollPush(ctx context.Context) (PushNotification, bool, error) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return PushNotification{}, false, ErrAccountStopped
	}
	if c.push == nil {
		push := newPushConnection(&c.state, c.state.LongHost, c.mmtlsOpts, c.pushOpener)
		push.cursor = func(ctx context.Context) ([]byte, error) {
			return c.LoadSyncCursor(ctx)
		}
		push.cookie = func() []byte {
			c.mu.Lock()
			defer c.mu.Unlock()
			return append([]byte(nil), c.state.Cookie...)
		}
		push.onCookie = func(cookie []byte) {
			c.mu.Lock()
			if !c.stopped {
				c.state.Cookie = append([]byte(nil), cookie...)
			}
			c.mu.Unlock()
		}
		c.push = push
	}
	push := c.push
	c.mu.Unlock()
	if push == nil {
		return PushNotification{}, false, ErrAccountStopped
	}
	return push.Poll(ctx)
}

// KeepalivePush sends a NOOP on an already-open notification transport. It is
// a no-op when push has not been opened.
func (c *AccountClient) KeepalivePush(ctx context.Context) error {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return ErrAccountStopped
	}
	push := c.push
	c.mu.Unlock()
	if push == nil {
		return nil
	}
	return push.Keepalive(ctx)
}

// Sync fetches one NewSync page. An empty cursor starts an initial sync.
func (c *AccountClient) Sync(ctx context.Context, cursor []byte) (SyncBatch, error) {
	if len(cursor) > 65536 {
		return SyncBatch{}, ErrInvalidQuery
	}
	wireCursor := cursor
	if len(wireCursor) == 0 {
		wireCursor = []byte{0}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return SyncBatch{}, ErrAccountStopped
	}
	request, err := wire.SyncRequest(wireCursor, c.state.Device.DeviceType, 6)
	if err != nil {
		return SyncBatch{}, err
	}
	reply, err := c.rpc(ctx, 138, "/cgi-bin/micromsg-bin/newsync", request)
	if err != nil {
		return SyncBatch{}, translateAccountError(err)
	}
	batch, err := wire.DecodeSync(reply, cursor)
	if err != nil {
		return SyncBatch{}, translateAccountError(err)
	}
	return convertSyncBatch(batch), nil
}

// DecodeAddMessage parses a command ID 5 payload for the account.
func DecodeAddMessage(payload []byte, ownUsername string) (*AddMessage, error) {
	message, err := wire.DecodeAddMessage(payload, ownUsername)
	if err != nil {
		return nil, err
	}
	content := append([]byte(nil), message.Content...)
	inline := append([]byte(nil), message.InlineData...)
	raw := append([]byte(nil), message.Raw...)
	return &AddMessage{
		From:            message.From,
		To:              message.To,
		Peer:            message.Peer,
		SenderID:        cloneStringPtr(message.SenderID),
		Outgoing:        message.Outgoing,
		ServerMessageID: cloneStringPtr(message.ServerMessageID),
		Numbered1:       message.Numbered1,
		MessageType:     message.MessageType,
		Content:         content,
		ContentText:     cloneStringPtr(message.ContentText),
		Numbered6:       message.Numbered6,
		Numbered7:       message.Numbered7,
		InlineData:      inline,
		CreatedAt:       message.CreatedAt,
		MsgSource:       append([]byte(nil), message.MsgSource...),
		Opaque11:        append([]byte(nil), message.Opaque11...),
		Numbered13:      cloneUint32Ptr(message.Numbered13),
		Raw:             raw,
	}, nil
}

func (c *AccountClient) authenticatedRPC(ctx context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
	short, err := c.shortSessionLocked(ctx)
	if err != nil {
		return nil, err
	}
	packet, err := business.PrepareAuthenticated(business.AuthState{
		ClientVersion: c.state.Device.ClientVersion,
		UIN:           c.state.UIN,
		Cookie:        c.state.Cookie,
		SessionKey:    c.state.SessionKey,
		RequestKey:    c.state.RequestKey,
		ResponseKey:   c.state.ResponseKey,
	}, cgi, request)
	if err != nil {
		return nil, err
	}
	defer packet.Zero()
	reply, err := mmtls.ShortExchange(ctx, short, c.state.ShortHost, path, packet.Packet, c.mmtlsOpts)
	if err != nil {
		c.invalidateShortLocked()
		return nil, err
	}
	plain, cookie, err := packet.DecodeVerifiedTransportReply(reply)
	if err != nil {
		return nil, err
	}
	if len(cookie) != 0 {
		if len(cookie) > 15 {
			return nil, errors.New("invalid auth cookie")
		}
		c.state.Cookie = append([]byte(nil), cookie...)
	}
	return plain, nil
}

func (c *AccountClient) shortSessionLocked(ctx context.Context) (*mmtls.ShortSession, error) {
	if c.short != nil && shortSessionValid(c.short, c.issued, time.Now()) {
		return c.short, nil
	}
	session, err := mmtls.Connect(ctx, c.state.LongHost, c.mmtlsOpts)
	if err != nil {
		return nil, err
	}
	short := cloneShortSession(session.Short)
	_ = session.Close()
	c.short = &short
	c.issued = time.Now()
	return c.short, nil
}

func (c *AccountClient) invalidateShortLocked() {
	if c.short == nil {
		return
	}
	zero(c.short.AccessPSK)
	zero(c.short.Ticket.Opaque)
	zero(c.short.Ticket.Nonce)
	c.short = nil
}

func shortSessionValid(short *mmtls.ShortSession, issued, now time.Time) bool {
	if short == nil || short.Ticket.Lifetime == 0 {
		return false
	}
	lifetime := time.Duration(short.Ticket.Lifetime) * time.Second
	if lifetime <= time.Minute {
		return false
	}
	lifetime -= time.Minute
	if lifetime > time.Hour {
		lifetime = time.Hour
	}
	return now.Sub(issued) < lifetime
}

func cloneShortSession(short mmtls.ShortSession) mmtls.ShortSession {
	out := mmtls.ShortSession{
		AccessPSK: append([]byte(nil), short.AccessPSK...),
		Ticket: mmtls.Ticket{
			Kind:     short.Ticket.Kind,
			Lifetime: short.Ticket.Lifetime,
			Reserved: short.Ticket.Reserved,
			Nonce:    append([]byte(nil), short.Ticket.Nonce...),
			Opaque:   append([]byte(nil), short.Ticket.Opaque...),
		},
	}
	return out
}

func cloneAccountState(in *AccountState) *AccountState {
	if in == nil {
		return nil
	}
	out := *in
	out.Device.DeviceID = append([]byte(nil), in.Device.DeviceID...)
	out.Cookie = append([]byte(nil), in.Cookie...)
	out.SessionKey = append([]byte(nil), in.SessionKey...)
	out.RequestKey = append([]byte(nil), in.RequestKey...)
	out.ResponseKey = append([]byte(nil), in.ResponseKey...)
	out.AutoAuthKey = append([]byte(nil), in.AutoAuthKey...)
	out.KeyInfo = append([]byte(nil), in.KeyInfo...)
	out.DatabasePassword = append([]byte(nil), in.DatabasePassword...)
	out.AuthSnapshot.Response = append([]byte(nil), in.AuthSnapshot.Response...)
	out.AuthSnapshot.Auth = append([]byte(nil), in.AuthSnapshot.Auth...)
	out.AuthSnapshot.Account = append([]byte(nil), in.AuthSnapshot.Account...)
	out.AuthSnapshot.Network = append([]byte(nil), in.AuthSnapshot.Network...)
	out.AuthSnapshot.AXAuth = append([]byte(nil), in.AuthSnapshot.AXAuth...)
	return &out
}

func convertTextSendResult(result wire.TextSendResult) TextSendResult {
	return TextSendResult{
		Accepted:                   result.Accepted,
		OuterCode:                  result.OuterCode,
		ItemCode:                   cloneInt32Ptr(result.ItemCode),
		ServerMessageID:            cloneStringPtr(result.ServerMessageID),
		ReturnedDestinationMatches: result.ReturnedDestinationMatches,
		ReturnedClientIDMatches:    result.ReturnedClientIDMatches,
	}
}

func convertSyncBatch(batch wire.SyncBatch) SyncBatch {
	out := SyncBatch{
		Code:         batch.Code,
		Flags:        batch.Flags,
		Cursor:       append([]byte(nil), batch.Cursor...),
		Continuation: batch.Continuation,
	}
	for _, command := range batch.Commands {
		out.Commands = append(out.Commands, SyncCommand{
			ID:      command.ID,
			Payload: append([]byte(nil), command.Payload...),
		})
	}
	return out
}

func translateAccountError(err error) error {
	if err == nil {
		return nil
	}
	var businessRejected *business.ServiceRejected
	if errors.As(err, &businessRejected) {
		return &ServiceRejected{Service: businessRejected.Service, Code: businessRejected.Code}
	}
	var wireRejected *wire.ServiceRejected
	if errors.As(err, &wireRejected) {
		return &ServiceRejected{Service: wireRejected.Service, Code: wireRejected.Code}
	}
	return err
}

func cloneStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}

func cloneInt32Ptr(value *int32) *int32 {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}

func cloneUint32Ptr(value *uint32) *uint32 {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}
