package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const (
	maxFileSendDestinationBytes = 512
	maxFileSendNameBytes        = 255
	// maxFileSendBytes is the default outgoing file read ceiling (100 MiB).
	// Files <= 25 MiB - 17 use single-upload CDN; larger files automatically use
	// the multiphase safe-CDN upload path (configurable up to 512 MiB via
	// Options.MaxFileBytes).
	maxFileSendBytes     = 100 << 20
	hardMaxFileSendBytes = 512 << 20
	// Keep the stored outbox wrapper within the card parser's bound so a sent
	// file remains readable through MessageRawPayload.
	maxFileStoredXMLBytes = maxCardContentBytes - len(shareMessagePrefix) - len(shareMessageSuffix)
)

type payloadKind uint8

const (
	payloadAttachment payloadKind = iota
	payloadImage
	payloadVideo
	payloadVoice
	payloadAudioTranscode
	payloadUnsupported
)

// MessageSendFile uploads and sends one image, video, SILK voice note, or file
// attachment. JPEG/PNG/GIF/WebP payloads become type-3 image messages; MP4/MOV
// payloads become type-43 video messages; SILK v3 (or transcoded audio when
// Options.VoiceTranscoder is configured) becomes a type-34 voice message; other
// content becomes a subtype-6 app message (switching to multiphase upload above
// 25 MiB). URL and UUID FileBoxes are rejected so the adapter never performs
// hidden network or storage reads.
func (p *PuppetLinux) MessageSendFile(conversationID string, fileBox *filebox.FileBox) (string, error) {
	if !validDestination(conversationID, maxFileSendDestinationBytes) ||
		fileBox == nil || !validFileSendName(fileBox.Name) {
		return "", ErrInvalidFile
	}
	if !supportedFileBoxType(fileBox.Type()) {
		return "", ErrUnsupported
	}
	session, timeout, err := p.mediaSession()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	data, err := readOutgoingFile(ctx, fileBox, p.maxFileSendLimit())
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidFile, err)
	}
	sender := session.OwnUsername()
	if !validShareSender(sender) {
		return "", ErrInvalidFile
	}
	idempotencyKey, err := newIdempotencyKey()
	if err != nil {
		return "", err
	}
	createdAt := time.Now()
	switch classifyOutgoingMedia(fileBox.Name, data, p.opts.VoiceTranscoder != nil) {
	case payloadImage:
		return p.sendImage(ctx, session, conversationID, fileBox.Name, data, sender, idempotencyKey, createdAt)
	case payloadVideo:
		return p.sendVideo(ctx, session, conversationID, fileBox.Name, data, sender, idempotencyKey, createdAt)
	case payloadVoice:
		return p.sendVoice(ctx, session, conversationID, fileBox.Name, data, 0, sender, idempotencyKey, createdAt)
	case payloadAudioTranscode:
		silkData, durMS, err := p.opts.VoiceTranscoder.EncodeSILK(ctx, fileBox.Name, data)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrMediaUpload, err)
		}
		return p.sendVoice(ctx, session, conversationID, fileBox.Name, silkData, durMS, sender, idempotencyKey, createdAt)
	case payloadUnsupported:
		return "", ErrUnsupported
	default:
		return p.sendAttachment(ctx, session, conversationID, fileBox.Name, data, sender, idempotencyKey, createdAt)
	}
}

func (p *PuppetLinux) maxFileSendLimit() int {
	if p.opts.MaxFileBytes > 0 {
		if p.opts.MaxFileBytes > hardMaxFileSendBytes {
			return hardMaxFileSendBytes
		}
		return p.opts.MaxFileBytes
	}
	return maxFileSendBytes
}

func (p *PuppetLinux) sendImage(ctx context.Context, session driver.AccountSession, destination, fileName string,
	data []byte, sender, idempotencyKey string, createdAt time.Time) (string, error) {
	result, err := session.SendImage(ctx, destination, fileName, data, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapMediaSendError(err)
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "uploadmsgimg", Code: result.ServiceCode}
	}
	if result.ServerMessageID == nil || !result.ClientIDMatches {
		return "", ErrSendUncertain
	}
	content := result.Content
	if content == "" || len(content) > maxCardContentBytes || !strings.HasPrefix(content, shareMessagePrefix) {
		return "", ErrSendUncertain
	}
	id := p.storeOutgoing(destination, sender, createdAt, 3, "3", content, result.ServerMessageID)
	p.storeOutboxMedia(id, fileName, data)
	return id, nil
}

func (p *PuppetLinux) sendVideo(ctx context.Context, session driver.AccountSession, destination, fileName string,
	data []byte, sender, idempotencyKey string, createdAt time.Time) (string, error) {
	ms, ok := session.(driver.MediaSession)
	if !ok {
		return "", ErrUnsupported
	}
	result, err := ms.SendVideo(ctx, destination, fileName, data, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapMediaSendError(err)
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "uploadvideo", Code: result.ServiceCode}
	}
	if result.ServerMessageID == nil {
		return "", ErrSendUncertain
	}
	content := result.Content
	if content == "" || len(content) > maxCardContentBytes {
		return "", ErrSendUncertain
	}
	id := p.storeOutgoing(destination, sender, createdAt, 43, "43", content, result.ServerMessageID)
	p.storeOutboxMedia(id, fileName, data)
	return id, nil
}

func (p *PuppetLinux) sendVoice(ctx context.Context, session driver.AccountSession, destination, fileName string,
	data []byte, durationMS uint32, sender, idempotencyKey string, createdAt time.Time) (string, error) {
	ms, ok := session.(driver.MediaSession)
	if !ok {
		return "", ErrUnsupported
	}
	result, err := ms.SendVoice(ctx, destination, data, durationMS, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapMediaSendError(err)
	}
	if result.NeedsReview {
		return "", ErrSendUncertain
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "uploadvoice", Code: result.ServiceCode}
	}
	if result.ServerMessageID == nil || !result.ClientIDMatches {
		return "", ErrSendUncertain
	}
	content := result.Content
	if content == "" || len(content) > maxCardContentBytes {
		return "", ErrSendUncertain
	}
	id := p.storeOutgoing(destination, sender, createdAt, 34, "34", content, result.ServerMessageID)
	p.storeOutboxMedia(id, fileName, data)
	return id, nil
}

func (p *PuppetLinux) sendAttachment(ctx context.Context, session driver.AccountSession, destination, fileName string,
	data []byte, sender, idempotencyKey string, createdAt time.Time) (string, error) {
	result, err := session.SendFile(ctx, destination, fileName, data, driver.SendOptions{
		IdempotencyKey: idempotencyKey,
		CreatedAt:      createdAt,
	})
	if err != nil {
		return "", mapMediaSendError(err)
	}
	if !result.Accepted {
		return "", &driver.ServiceRejected{Service: "sendapp", Code: result.ServiceCode}
	}
	if result.ServerMessageID == nil || !result.ClientIDMatches || result.Content == "" ||
		len(result.Content) > maxFileStoredXMLBytes {
		return "", ErrSendUncertain
	}
	storedContent := shareMessagePrefix + result.Content + shareMessageSuffix
	id := p.storeOutgoing(destination, sender, createdAt, 49, "49", storedContent, result.ServerMessageID)
	p.storeOutboxMedia(id, fileName, data)
	return id, nil
}

func mapMediaSendError(err error) error {
	if errors.Is(err, driver.ErrSessionStopped) {
		return err
	}
	if errors.Is(err, driver.ErrMediaUpload) {
		return fmt.Errorf("%w: %v", ErrMediaUpload, err)
	}
	var rejected *driver.ServiceRejected
	if errors.As(err, &rejected) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrSendUncertain, err)
}

func (p *PuppetLinux) storeOutgoing(destination, sender string, createdAt time.Time, messageType int64,
	localType, content string, serverID *string) string {
	peer := destination
	outgoing := true
	senderCopy := sender
	seq := p.nextSyncSeq()
	message := model.Message{
		ID: model.MessageID{
			Database: "outbox",
			Table:    outboxTable(destination),
			LocalID:  strconv.FormatUint(seq, 10),
		},
		ServerID:   cloneString(serverID),
		Peer:       &peer,
		Sender:     &senderCopy,
		Outgoing:   &outgoing,
		Type:       messageType,
		LocalType:  localType,
		CreateTime: createdAt.Unix(),
		Content:    model.DecodedField{Text: &content, State: model.DecodeUTF8},
	}
	p.observeMessageEntities(peer, sender, nil)
	if p.store != nil {
		p.store.put(message, "")
	}
	if serverID != nil {
		p.recordOutboxRecall(message.ID.String(), peer, *serverID, seq, createdAt)
	}
	return message.ID.String()
}

func (p *PuppetLinux) mediaSession() (driver.AccountSession, time.Duration, error) {
	p.mu.Lock()
	session := p.session
	timeout := p.opts.MediaTimeout
	p.mu.Unlock()
	if session == nil {
		return nil, 0, ErrUnsupported
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return session, timeout, nil
}

func validFileSendName(value string) bool {
	if value == "" || len(value) > maxFileSendNameBytes || value == "." || value == ".." ||
		strings.ContainsAny(value, `/\`) || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func supportedFileBoxType(boxType filebox.Type) bool {
	switch boxType {
	case filebox.TypeBase64, filebox.TypeBuffer, filebox.TypeFile, filebox.TypeStream:
		return true
	default:
		return false
	}
}

func isSILKBytes(data []byte) bool {
	return (len(data) >= 10 && string(data[1:10]) == "#!SILK_V3") ||
		(len(data) >= 9 && string(data[:9]) == "#!SILK_V3")
}

func classifyOutgoingMedia(name string, data []byte, hasTranscoder bool) payloadKind {
	if isSILKBytes(data) || strings.EqualFold(path.Ext(name), ".sil") {
		return payloadVoice
	}
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return payloadImage
	}
	if strings.HasPrefix(contentType, "image/") {
		return payloadUnsupported
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".mp4" || ext == ".mov" || ext == ".m4v" || strings.HasPrefix(contentType, "video/") {
		return payloadVideo
	}
	extMIME := mime.TypeByExtension(ext)
	if strings.HasPrefix(extMIME, "video/") {
		return payloadVideo
	}
	if strings.HasPrefix(extMIME, "audio/") || strings.HasPrefix(contentType, "audio/") {
		if hasTranscoder {
			return payloadAudioTranscode
		}
		return payloadUnsupported
	}
	return payloadAttachment
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func readOutgoingFile(ctx context.Context, box *filebox.FileBox, limit int) ([]byte, error) {
	reader, err := box.ToReader()
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: reader}, int64(limit)+1))
	if closer, ok := reader.(io.Closer); ok {
		if closeErr := closer.Close(); closeErr != nil && readErr == nil {
			readErr = closeErr
		}
	}
	if readErr != nil {
		return nil, readErr
	}
	if len(data) == 0 || len(data) > limit {
		return nil, errors.New("invalid file size")
	}
	return data, nil
}
