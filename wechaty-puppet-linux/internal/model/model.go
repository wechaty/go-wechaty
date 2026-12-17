// Package model defines the WeChat profile model and repository ports. It has
// no dependency on SQLite, the network, go-wechaty or a particular storage
// backend.
package model

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

var (
	// ErrInvalidProfile reports an unusable profile location.
	ErrInvalidProfile = errors.New("invalid profile")
	// ErrInvalidKeyFile reports malformed or inconsistent key material.
	ErrInvalidKeyFile = errors.New("invalid or unsupported key file")
	// ErrInsecureKeyFile reports a keys file that is not owner-only.
	ErrInsecureKeyFile = errors.New("keys file must be a private regular file")
	// ErrAccountMismatch reports keys bound to a different account directory.
	ErrAccountMismatch = errors.New("keys are bound to a different account directory")
	// ErrKeyMismatch reports a key that does not authenticate a database.
	ErrKeyMismatch = errors.New("key does not match database")
	// ErrUnsupportedSchema reports a database layout this reader does not know.
	ErrUnsupportedSchema = errors.New("unsupported profile schema")
	// ErrUnavailable reports a database that was not opened or lacks a capability.
	ErrUnavailable = errors.New("profile resource unavailable")
	// ErrNotCached reports a missing record; it does not prove remote deletion.
	ErrNotCached = errors.New("profile record not cached")
	// ErrWALUnsupported reports a pending WAL or hot journal.
	ErrWALUnsupported = errors.New("profile database has a pending WAL or journal")
	// ErrResourceLimit reports an exceeded size/count/row bound.
	ErrResourceLimit = errors.New("profile resource limit exceeded")
	// ErrInvalidQuery reports an invalid identifier or query.
	ErrInvalidQuery = errors.New("invalid profile query")
	// ErrUnsupportedImage reports a cached image format this reader does not decode.
	ErrUnsupportedImage = errors.New("unsupported cached image format")
	// ErrUnsupportedFile reports a cached media path that is a symlink or not a
	// regular file.
	ErrUnsupportedFile = errors.New("unsupported cached media file")
	// ErrUnsupportedMedia reports a message whose media kind this reader cannot
	// serve from the local cache.
	ErrUnsupportedMedia = errors.New("unsupported cached media message")
	// ErrInvalidDat reports malformed cached-media DAT framing or encryption.
	ErrInvalidDat = errors.New("invalid cached media DAT")
	// ErrImageQualityUnavailable reports a cache variant that is not advertised
	// by the native message-resource records.
	ErrImageQualityUnavailable = errors.New("requested image quality is not cached")
	// ErrSourceChanged reports a profile file that changed while it was read.
	ErrSourceChanged = errors.New("profile source changed during read")
	// ErrInvalidMetadata reports ambiguous or malformed profile rows.
	ErrInvalidMetadata = errors.New("invalid profile metadata")
)

// ListQuery bounds a contact/group/member/thread listing. Limit <= 0 uses the
// configured maximum.
type ListQuery struct {
	Search string
	Limit  int
}

// MessageQuery bounds a message listing. BeforeTime/BeforeLocalID implement
// descending pagination; zero values mean no bound. Chat limits the scan to one
// message table.
type MessageQuery struct {
	Chat          string
	OwnUsername   string
	Limit         int
	BeforeTime    int64
	BeforeLocalID int64
	Type          int64
}

// CachedBytes is one verified local cache entry.
type CachedBytes struct {
	MediaType string
	SHA256    string
	Bytes     []byte
	// FileName is the sanitized original attachment name when the cache knows
	// one. It is empty for avatars, images, video and voice.
	FileName string
	// VoiceLengthMillis is the advertised encoded-voice duration when the
	// source message carries one.
	VoiceLengthMillis *int64
	SourceDatabase    string
	SourceTable       string
}

// ImageQuality selects a cached image variant.
type ImageQuality uint8

const (
	// ImageQualityBest prefers a verified original, then the largest variant.
	ImageQualityBest ImageQuality = iota
	// ImageQualityOriginal requires a variant whose plaintext matches the MD5
	// advertised by the message XML.
	ImageQualityOriginal
	// ImageQualityStandard requires the resource-bound unsuffixed variant.
	ImageQualityStandard
	// ImageQualityThumbnail requires the resource-bound `_t` variant.
	ImageQualityThumbnail
)

// VerifiedImageQuality describes how a returned image's role was established.
type VerifiedImageQuality uint8

const (
	// VerifiedImageUnknown means only the hardlink filename identified the variant.
	VerifiedImageUnknown VerifiedImageQuality = iota
	// VerifiedImageOriginal means the plaintext MD5 matches the message XML.
	VerifiedImageOriginal
	// VerifiedImageStandard means the native resource records bind the
	// unsuffixed file name and encoded size.
	VerifiedImageStandard
	// VerifiedImageThumbnail means the native resource records bind the `_t` file
	// name and encoded size.
	VerifiedImageThumbnail
)

// CachedImage is one decoded cached image and its provenance.
type CachedImage struct {
	Media        CachedBytes
	Quality      VerifiedImageQuality
	Width        int
	Height       int
	CacheVariant string
}

// Contact is one retained contact row.
type Contact struct {
	Username  string
	LocalID   string
	Label     string
	Nickname  *string
	Remark    *string
	Alias     *string
	LocalType *int64
	IsGroup   bool
}

// Group is one retained chat_room row.
type Group struct {
	Username         string
	LocalID          string
	Label            string
	Owner            *string
	AdministratorIDs []string
	Announcement     *string
}

// GroupMember is one member of a group.
type GroupMember struct {
	Username        string
	LocalID         string
	Label           string
	RoomDisplayName *string
	Contact         Contact
}

// Thread is one SessionTable row.
type Thread struct {
	Username      string
	Label         string
	UnreadCount   *int64
	Hidden        *bool
	SortTimestamp *int64
	LastTimestamp *int64
}

// DecodeState describes how a message field was decoded.
type DecodeState uint8

const (
	// DecodeNull means the field is SQL NULL.
	DecodeNull DecodeState = iota
	// DecodeUTF8 means the field is valid UTF-8 text.
	DecodeUTF8
	// DecodeZstd means the field was zstd-compressed and decoded.
	DecodeZstd
	// DecodeInvalidUTF8 means the bytes are not valid UTF-8.
	DecodeInvalidUTF8
	// DecodeUnsupportedCompression means the WCDB compression flag is unknown.
	DecodeUnsupportedCompression
	// DecodeInvalidCompressedData means the compressed bytes could not decode.
	DecodeInvalidCompressedData
)

// DecodedField is a bounded message content/source field.
type DecodedField struct {
	Text            *string
	State           DecodeState
	CompressionFlag *int64
}

// MessageID identifies one source-qualified message row.
type MessageID struct {
	Database string
	Table    string
	LocalID  string
}

// String returns an opaque Wechaty-friendly message ID.
func (id MessageID) String() string {
	raw := id.Database + "\x00" + id.Table + "\x00" + id.LocalID
	return "msg_" + base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// ParseMessageID parses a value produced by MessageID.String.
func ParseMessageID(s string) (MessageID, error) {
	if !strings.HasPrefix(s, "msg_") {
		return MessageID{}, ErrInvalidQuery
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, "msg_"))
	if err != nil {
		return MessageID{}, ErrInvalidQuery
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 3 || !validMessageTable(parts[1]) {
		return MessageID{}, ErrInvalidQuery
	}
	if _, err := strconv.ParseInt(parts[2], 10, 64); err != nil {
		return MessageID{}, ErrInvalidQuery
	}
	return MessageID{Database: parts[0], Table: parts[1], LocalID: parts[2]}, nil
}

// Message is one retained message row.
type Message struct {
	ID         MessageID
	ServerID   *string
	Peer       *string
	Sender     *string
	Outgoing   *bool
	Type       int64
	LocalType  string
	CreateTime int64
	Seq        *string
	Content    DecodedField
	Source     DecodedField
}

// MessageTable identifies one chat table in one profile message shard.
type MessageTable struct {
	Database string
	Table    string
	Chat     string
}

func validMessageTable(name string) bool {
	if len(name) != 36 || !strings.HasPrefix(name, "Msg_") {
		return false
	}
	for i := 4; i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// ValidMessageTable reports whether name has the native Msg_<32 hex> shape.
func ValidMessageTable(name string) bool { return validMessageTable(name) }
