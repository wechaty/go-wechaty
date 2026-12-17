package driver

import "context"

// RoomQRCodeResult holds a group's invite QR image and/or URL from CGI 168.
type RoomQRCodeResult struct {
	Image []byte
	URL   string
}

// LocationInput carries a static location pin for CGI 522 type-48 submission.
type LocationInput struct {
	Latitude  float64
	Longitude float64
	Name      string
	Address   string
	Scale     int32
}

// ContactLabel is one WeChat contact tag/label.
type ContactLabel struct {
	ID   uint32
	Name string
}

// ExtendedSession is an optional AccountSession extension providing non-empty
// room announcements, room QR codes, contact card and location sends, native
// app-message forwarding, and contact tag/label management.
type ExtendedSession interface {
	SetRoomAnnouncement(ctx context.Context, roomID, text string) (RoomMutationReceipt, error)
	RoomQRCode(ctx context.Context, roomID string) (RoomQRCodeResult, error)
	SendContactCard(ctx context.Context, destination, contactID string, options SendOptions) (SendReceipt, string, error)
	SendLocation(ctx context.Context, destination string, loc LocationInput, options SendOptions) (SendReceipt, string, error)
	ForwardAppMessage(ctx context.Context, destination, rawXML string, options SendOptions) (AppSendReceipt, string, error)
	ListContactLabels(ctx context.Context) ([]ContactLabel, error)
	ContactLabelIDs(ctx context.Context, contactID string) ([]uint32, error)
	AddContactLabel(ctx context.Context, name string) (ContactLabel, error)
	DeleteContactLabel(ctx context.Context, labelID uint32) error
	SetContactLabels(ctx context.Context, contactID string, labelIDs []uint32) error
}
