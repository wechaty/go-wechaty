package model

// ProfileReader is the read-only profile surface used by application and
// adapter code. Implementations may use the official SQLite profile or a
// derived snapshot.
type ProfileReader interface {
	Contacts(query ListQuery) ([]Contact, error)
	Contact(username string) (Contact, error)
	Groups(query ListQuery) ([]Group, error)
	Group(username string) (Group, error)
	GroupMembers(room string, query ListQuery) ([]GroupMember, error)
	Threads(query ListQuery) ([]Thread, error)
	Messages(query MessageQuery) ([]Message, error)
	Message(id MessageID) (Message, error)
}

// AvatarReader reads cached profile pictures.
type AvatarReader interface {
	Avatar(username string) (CachedBytes, error)
}

// ImageReader reads cached message images.
type ImageReader interface {
	CachedImage(id MessageID, quality ImageQuality) (CachedImage, error)
}

// AttachmentReader reads cached files and video.
type AttachmentReader interface {
	CachedFile(id MessageID) (CachedBytes, error)
	CachedVideo(id MessageID) (CachedBytes, error)
}

// VoiceReader reads cached encoded voice.
type VoiceReader interface {
	CachedVoice(id MessageID) (CachedBytes, error)
}

// Repository is the complete read surface for an imported profile.
type Repository interface {
	ProfileReader
	AvatarReader
	ImageReader
	AttachmentReader
	VoiceReader
}

// MessageTableSource enumerates chat tables for snapshot import. Implementations
// backed by an official profile expose this; snapshot readers implement
// MessageTableReader from the manifest instead.
type MessageTableSource interface {
	MessageTables() ([]MessageTable, error)
}

// MessageTableReader enumerates chat tables available in a snapshot.
type MessageTableReader interface {
	MessageTables() ([]MessageTable, error)
}
