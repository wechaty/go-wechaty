// Package driver defines the backend-neutral login, account session, sync,
// inventory, media, and extended capability contracts consumed by package
// puppet. It depends only on the Go standard library and profile/model.
package driver

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrSessionStopped reports an account operation rejected because the session
// was logged out or closed. The request was not submitted.
var ErrSessionStopped = errors.New("account session stopped")

// ErrFriendSearchRequired reports an add-friend attempt without a matching,
// unexpired in-memory discovery ticket.
var ErrFriendSearchRequired = errors.New("friend search ticket required")

// ErrContactUnavailable reports a contact lookup slot the service marked
// unavailable. It does not prove deletion or permanent unavailability.
var ErrContactUnavailable = errors.New("contact unavailable")

// ErrMediaUpload reports a pre-submission CDN upload failure. The message was
// not submitted and retrying is safe.
var ErrMediaUpload = errors.New("media upload failed")

// LoginStatus is the application-level state of a QR login attempt.
type LoginStatus uint8

const (
	// LoginPending means the QR challenge has not been scanned.
	LoginPending LoginStatus = iota
	// LoginScanned means the challenge was scanned and awaits approval.
	LoginScanned
	// LoginApproved means the phone approved the challenge; the session is ready.
	LoginApproved
	// LoginExpired means the attempt passed its local deadline.
	LoginExpired
	// LoginCancelled means the caller cancelled the attempt.
	LoginCancelled
	// LoginRejected means the server returned a terminal rejection.
	LoginRejected
	// LoginCompleted means the approval was consumed.
	LoginCompleted
)

// String returns a stable status name.
func (s LoginStatus) String() string {
	switch s {
	case LoginPending:
		return "pending"
	case LoginScanned:
		return "scanned"
	case LoginApproved:
		return "approved"
	case LoginExpired:
		return "expired"
	case LoginCancelled:
		return "cancelled"
	case LoginRejected:
		return "rejected"
	case LoginCompleted:
		return "completed"
	default:
		return fmt.Sprintf("LoginStatus(%d)", uint8(s))
	}
}

// LoginChallenge is the public QR challenge. QRCode is a PNG image.
type LoginChallenge struct {
	QRCode    []byte
	ExpiresAt time.Time
}

// LoginAttempt is one in-flight QR login. Poll is repeatable; Complete
// consumes the approval. Close zeroes the attempt's secret material.
type LoginAttempt interface {
	Challenge() LoginChallenge
	Poll(ctx context.Context) (LoginStatus, error)
	Complete(ctx context.Context) (AccountSession, error)
	Close()
}

// LoginService starts QR login attempts.
type LoginService interface {
	Start(ctx context.Context, computerName string) (LoginAttempt, error)
}

// SendOptions describes one account send.
type SendOptions struct {
	// IdempotencyKey is the native client ID and must be non-empty. It is a
	// correlation key, not a server-side idempotency guarantee.
	IdempotencyKey string
	CreatedAt      time.Time
	// Source is optional native app-message source XML for SendText. It stays
	// empty for plain text and carries the atuserlist for mentions. SendApp
	// ignores it.
	Source string
}

// SendReceipt is one verified text-send result.
type SendReceipt struct {
	Accepted                   bool
	OuterCode                  int32
	ItemCode                   *int32
	ServerMessageID            *string
	ReturnedDestinationMatches bool
	ReturnedClientIDMatches    bool
}

// AppSendReceipt is one verified app-message send result.
type AppSendReceipt struct {
	Accepted        bool
	ServiceCode     int32
	ServerMessageID *string
	ClientIDMatches bool
}

// FileSendReceipt is one file-send reply plus its local metadata XML. Accepted
// reflects the service outcome and may be false with a rejection code.
type FileSendReceipt struct {
	AppSendReceipt
	Content string
}

// ImageSendReceipt is one image-send reply plus its local metadata XML.
type ImageSendReceipt struct {
	AppSendReceipt
	Content string
}

// RecallRequest is one exact own-message recall target. LocalID and CreateTime
// are the native source values; they are not Wechaty message IDs.
type RecallRequest struct {
	PeerUsername    string
	ServerMessageID string
	LocalID         uint32
	CreateTime      uint32
}

// RecallReceipt is one verified native recall reply. A service rejection is a
// definite failure, not an uncertain outcome.
type RecallReceipt struct {
	Accepted    bool
	ServiceCode int32
}

// RoomMutationReceipt is one verified group create/add/remove reply. RoomID is
// set only for creation; Uncertain marks the native -433 outcome.
type RoomMutationReceipt struct {
	Accepted    bool
	ServiceCode int32
	RoomID      string
	Uncertain   bool
}

// FriendSearchResult is one discovery match. Private verification tickets stay
// behind the adapter.
type FriendSearchResult struct {
	Username string
}

// ContactMutationReceipt is one verified contact write reply.
type ContactMutationReceipt struct {
	Accepted    bool
	ServiceCode int32
	Uncertain   bool
}

// SyncCursor is an opaque synchronization continuation token. The application
// treats it as bytes and does not interpret the native encoding.
type SyncCursor []byte

// SyncMessage is one decoded message event from synchronization.
type SyncMessage struct {
	Peer            string
	SenderID        *string
	Outgoing        bool
	ServerMessageID *string
	Type            int32
	Text            *string
	Source          string
	CreatedAt       time.Time
	DedupeKey       string
}

// SyncBatch is one synchronization page.
type SyncBatch struct {
	Messages        []SyncMessage
	Contacts        []SyncContact
	DeletedContacts []string
	Cursor          SyncCursor
	Continuation    bool
	// Warnings reports commands that could not be decoded. The page remains
	// valid; callers should surface the warnings and still advance the cursor.
	Warnings []error
}

// AccountSession is an authenticated account used for sends, synchronization
// and logout. Cursor persistence and native transport stay behind the adapter.
// Close releases the session's credentials.
type AccountSession interface {
	OwnUsername() string
	SendText(ctx context.Context, destination, content string, options SendOptions) (SendReceipt, error)
	// SendApp submits one pre-rendered app message and never retries. The
	// destination and content bounds are enforced by the adapter.
	SendApp(ctx context.Context, destination, content string, options SendOptions) (AppSendReceipt, error)
	// SendFile uploads one ordinary file and submits it once as an app message.
	// CDN/upload failures happen before submission and return ErrMediaUpload;
	// transport or decode failures after submission leave the outcome unknown.
	// Destinations are bounded at 512 bytes and files at the single-upload
	// plaintext ceiling. IdempotencyKey must be non-empty.
	SendFile(ctx context.Context, destination, fileName string, data []byte, options SendOptions) (FileSendReceipt, error)
	// SendImage encodes one JPEG/PNG/GIF image and submits it once as a type-3
	// message. Pre-submission failures return ErrMediaUpload; transport or
	// decode failures after submission leave the outcome unknown.
	SendImage(ctx context.Context, destination, fileName string, data []byte, options SendOptions) (ImageSendReceipt, error)
	// Recall submits one exact own-message recall and never retries. A
	// transport error leaves the outcome unknown.
	Recall(ctx context.Context, request RecallRequest) (RecallReceipt, error)
	// CreateRoom submits one group creation and never retries.
	CreateRoom(ctx context.Context, members []string, name string) (RoomMutationReceipt, error)
	// AddRoomMembers submits one member addition and never retries.
	AddRoomMembers(ctx context.Context, roomID string, members []string) (RoomMutationReceipt, error)
	// RemoveRoomMembers submits one member removal and never retries.
	RemoveRoomMembers(ctx context.Context, roomID string, members []string) (RoomMutationReceipt, error)
	// RenameRoom submits one group rename and never retries.
	RenameRoom(ctx context.Context, roomID, name string) (RoomMutationReceipt, error)
	// LeaveRoom submits the ordered group quit sequence and never retries.
	LeaveRoom(ctx context.Context, roomID string) (RoomMutationReceipt, error)
	// ClearRoomAnnouncement clears one group announcement and never retries.
	ClearRoomAnnouncement(ctx context.Context, roomID string) (RoomMutationReceipt, error)
	// SearchFriend performs one direct WeChat-ID discovery. The private ticket
	// is retained by the adapter for a later AddFriend.
	SearchFriend(ctx context.Context, query string) (FriendSearchResult, error)
	// AddFriend submits one verification request and never retries.
	AddFriend(ctx context.Context, username, message string) error
	// AcceptFriend accepts one incoming verification ticket and never retries.
	// The ticket is private account material and must not be logged.
	AcceptFriend(ctx context.Context, username, ticket string, scene uint32) error
	// SetContactAlias writes one personal remark using a fresh raw contact
	// snapshot. It never retries and does not write the profile.
	SetContactAlias(ctx context.Context, contactID, alias string) (ContactMutationReceipt, error)
	Sync(ctx context.Context, cursor SyncCursor) (SyncBatch, error)
	LoadSyncCursor(ctx context.Context) (SyncCursor, error)
	SaveSyncCursor(ctx context.Context, cursor SyncCursor) error
	// Logout submits one authenticated logout and never retries. The session
	// rejects further account requests after Logout. A transport error after
	// submission leaves the outcome unknown. Acceptance does not establish
	// saved-device revocation.
	Logout(ctx context.Context) error
	Close() error
}

// PushNotification is one native long-link notification.
type PushNotification struct {
	Command  uint32
	Selector uint32
}

// PushSession is an optional account surface for native long-link
// notifications. PollPush blocks until a notification or the context deadline;
// a deadline without a notification returns ok=false and no error.
type PushSession interface {
	PollPush(ctx context.Context) (PushNotification, bool, error)
	// Keepalive sends a NOOP on an already-open transport. It is a no-op when
	// the transport has not been opened.
	Keepalive(ctx context.Context) error
}

// ServiceRejected reports a verified non-zero service code. The adapter maps
// protocol-specific rejection types to this error.
type ServiceRejected struct {
	Service string
	Code    int32
}

// Error implements error and never includes credentials.
func (e *ServiceRejected) Error() string {
	return fmt.Sprintf("service %s rejected with code %d", e.Service, e.Code)
}
