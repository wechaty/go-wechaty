package driver

import "context"

// SyncContact is one decoded contact or chatroom metadata record from NewSync
// (commands 2/17) or CGI 182 getcontact.
type SyncContact struct {
	Username       string
	Nickname       string
	Remark         string
	Alias          string
	LargeAvatarURL string
	SmallAvatarURL string
	Sex            uint32
	BitMask        uint32
	BitVal         uint32
	Province       string
	City           string
	Signature      string
	ChatRoomOwner  string
}

// InitContactPage is one page of contact/chatroom identities from CGI 851.
type InitContactPage struct {
	ContactSequence uint32
	RoomSequence    uint32
	More            bool
	Usernames       []string
}

// RoomMemberInfo is one chatroom member record from CGI 551.
type RoomMemberInfo struct {
	Username        string
	Nickname        string
	RoomDisplayName string
	Flags           uint32
}

// RoomRoster is one chatroom member roster from CGI 551.
type RoomRoster struct {
	RoomID           string
	Version          uint32
	Members          []RoomMemberInfo
	FullMemberIDs    []string
	HasFullMemberIDs bool
	Owner            string
	AdminIDs         []string
	HasAdminIDs      bool
}

// GroupDetail is one chatroom detail reply from CGI 223.
type GroupDetail struct {
	GroupID      string
	Version      uint32
	Announcement string
	Editor       string
	PublishedAt  uint32
}

// AvatarData is one validated avatar image returned by online fetch.
type AvatarData struct {
	Bytes     []byte
	MediaType string
}

// InventorySession is an optional AccountSession capability for pure-online
// contact, room, member, announcement, and avatar synchronization.
type InventorySession interface {
	InitContacts(ctx context.Context, contactSeq, roomSeq uint32) (InitContactPage, error)
	LookupContacts(ctx context.Context, usernames []string) ([]SyncContact, error)
	LookupRoom(ctx context.Context, roomID string, version uint32) (RoomRoster, error)
	GroupDetail(ctx context.Context, roomID string) (GroupDetail, error)
	FetchAvatar(ctx context.Context, username, avatarURL string) (AvatarData, error)
}

// RuntimeContact is one persisted online contact record.
type RuntimeContact struct {
	Username       string `json:"username"`
	Nickname       string `json:"nickname,omitempty"`
	Remark         string `json:"remark,omitempty"`
	Alias          string `json:"alias,omitempty"`
	LargeAvatarURL string `json:"large_avatar_url,omitempty"`
	SmallAvatarURL string `json:"small_avatar_url,omitempty"`
	Sex            uint32 `json:"sex,omitempty"`
	Friend         bool   `json:"friend,omitempty"`
	Star           bool   `json:"star,omitempty"`
	Province       string `json:"province,omitempty"`
	City           string `json:"city,omitempty"`
	Signature      string `json:"signature,omitempty"`
	Hydrated       bool   `json:"hydrated,omitempty"`
}

// RuntimeRoomMember is one persisted online chatroom member entry.
type RuntimeRoomMember struct {
	Username        string `json:"username"`
	Nickname        string `json:"nickname,omitempty"`
	RoomDisplayName string `json:"room_display_name,omitempty"`
}

// RuntimeRoom is one persisted online chatroom record.
type RuntimeRoom struct {
	ID              string              `json:"id"`
	Topic           string              `json:"topic,omitempty"`
	Owner           string              `json:"owner,omitempty"`
	AdminIDs        []string            `json:"admin_ids,omitempty"`
	MemberIDs       []string            `json:"member_ids,omitempty"`
	Members         []RuntimeRoomMember `json:"members,omitempty"`
	Announcement    string              `json:"announcement,omitempty"`
	HasAnnouncement bool                `json:"has_announcement,omitempty"`
	AvatarURL       string              `json:"avatar_url,omitempty"`
	RosterVersion   uint32              `json:"roster_version,omitempty"`
	LastActiveAt    int64               `json:"last_active_at,omitempty"`
}

// RuntimeState is the serializable online contact/room cache persisted across
// restarts for an authenticated account.
type RuntimeState struct {
	Version         int                       `json:"version"`
	ContactSequence uint32                    `json:"contact_sequence,omitempty"`
	RoomSequence    uint32                    `json:"room_sequence,omitempty"`
	Contacts        map[string]RuntimeContact `json:"contacts,omitempty"`
	Rooms           map[string]RuntimeRoom    `json:"rooms,omitempty"`
}

// RuntimeStateStore persists online runtime state per account without leaking
// storage backend details into puppet.
type RuntimeStateStore interface {
	LoadRuntimeState(ctx context.Context, account string) (*RuntimeState, error)
	SaveRuntimeState(ctx context.Context, account string, state *RuntimeState) error
}
