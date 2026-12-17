package driver

import (
	"context"

	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

// VideoSendReceipt is one video-send reply plus its local metadata XML.
type VideoSendReceipt struct {
	AppSendReceipt
	Content string
}

// VoiceSendReceipt is one voice-send reply plus its local metadata XML.
type VoiceSendReceipt struct {
	AppSendReceipt
	NeedsReview bool
	Content     string
}

// MediaSession is an optional AccountSession extension providing online CDN
// media download/decryption plus native video and SILK voice sends.
type MediaSession interface {
	DownloadImage(ctx context.Context, messageXML string, quality model.ImageQuality) (model.CachedBytes, error)
	DownloadFile(ctx context.Context, messageXML string) (model.CachedBytes, error)
	DownloadVideo(ctx context.Context, messageXML string) (model.CachedBytes, error)
	DownloadVoice(ctx context.Context, serverMessageID, messageXML string) (model.CachedBytes, error)
	SendVideo(ctx context.Context, destination, fileName string, data []byte, options SendOptions) (VideoSendReceipt, error)
	SendVoice(ctx context.Context, destination string, silkBytes []byte, durationMS uint32, options SendOptions) (VoiceSendReceipt, error)
}

// VoiceTranscoder is an optional pluggable hook that converts non-SILK audio
// inputs (for example WAV/MP3/OGG via an external codec or ffmpeg) into a
// WeChat-compatible SILK v3 byte stream while keeping the core build CGO_ENABLED=0.
type VoiceTranscoder interface {
	EncodeSILK(ctx context.Context, fileName string, data []byte) (silkBytes []byte, durationMS uint32, err error)
}
