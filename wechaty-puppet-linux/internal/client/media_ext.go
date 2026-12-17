package client

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/media"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// SendVideoOptions configures one video send (CGI 149 uploadvideo).
type SendVideoOptions struct {
	IdempotencyKey string
	PlaySeconds    uint32
	Thumbnail      []byte
}

// VideoSendResult is one video-send reply plus its local metadata XML.
type VideoSendResult struct {
	AppSendResult
	Content string
}

// VoiceSendResult is one voice-send reply plus its local metadata XML.
type VoiceSendResult struct {
	AppSendResult
	NeedsReview bool
	Content     string
}

type mediaDownloader interface {
	Download(context.Context, media.DownloadDescriptor) (media.DownloadedMedia, error)
}

type videoUploader interface {
	UploadVideo(context.Context, *media.PreparedVideo) (media.UploadedVideo, error)
}

type largeFileUploader interface {
	UploadLargeFile(context.Context, *media.PreparedUpload, uint64) (media.UploadedFile, error)
}

func toWireCDNConfig(cfg CDNConfig) wire.CDNConfig {
	out := wire.CDNConfig{
		Version:       cfg.Version,
		UIN:           cfg.UIN,
		ClientVersion: cfg.ClientVersion,
		ClientOSType:  cfg.ClientOSType,
		AuthKey:       append([]byte(nil), cfg.AuthKey...),
		ServerIPs:     append([]string(nil), cfg.ServerIPs...),
		FrontID:       cfg.FrontID,
	}
	if cfg.Location != nil {
		out.Location = &wire.CDNLocation{
			Province: cfg.Location.Province,
			City:     cfg.Location.City,
			ISP:      cfg.Location.ISP,
		}
	}
	return out
}

func fromWireCDNConfig(cfg wire.CDNConfig) CDNConfig {
	out := CDNConfig{
		Version:       cfg.Version,
		UIN:           cfg.UIN,
		ClientVersion: cfg.ClientVersion,
		ClientOSType:  cfg.ClientOSType,
		AuthKey:       append([]byte(nil), cfg.AuthKey...),
		ServerIPs:     append([]string(nil), cfg.ServerIPs...),
		FrontID:       cfg.FrontID,
	}
	if cfg.Location != nil {
		out.Location = &CDNLocation{
			Province: cfg.Location.Province,
			City:     cfg.Location.City,
			ISP:      cfg.Location.ISP,
		}
	}
	return out
}

// LargeCDNConfig fetches one validated safe-CDN routing configuration via CGI 379.
func (c *AccountClient) LargeCDNConfig(ctx context.Context, route wire.LargeCDNRoute) (CDNConfig, error) {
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
	config, err := wire.DecodeLargeCDNConfig(reply, c.state.UIN, c.state.Device.ClientVersion, c.state.Device.DeviceType, route)
	if err != nil {
		return CDNConfig{}, translateAccountError(err)
	}
	return fromWireCDNConfig(config), nil
}

// DownloadMedia fetches and decrypts one bounded CDN media object.
func (c *AccountClient) DownloadMedia(ctx context.Context, desc media.DownloadDescriptor) (media.DownloadedMedia, error) {
	var (
		cfg CDNConfig
		err error
	)
	if !desc.Voice && desc.Kind == media.MediaLargeFile {
		cfg, err = c.LargeCDNConfig(ctx, wire.LargeCDNDownload)
	} else if !desc.Voice && desc.Kind == media.MediaVideo && desc.ExpectedBytes != nil && *desc.ExpectedBytes > media.MaxTransferBytes {
		cfg, err = c.LargeCDNConfig(ctx, wire.LargeCDNVideoDownload)
	} else {
		cfg, err = c.CDNConfig(ctx)
	}
	if err != nil {
		return media.DownloadedMedia{}, err
	}
	client, err := c.mediaFactory(toWireCDNConfig(cfg), 30*time.Second)
	if err != nil {
		return media.DownloadedMedia{}, err
	}
	dl, ok := client.(mediaDownloader)
	if !ok {
		return media.DownloadedMedia{}, errors.New("CDN client does not support downloads")
	}
	got, err := dl.Download(ctx, desc)
	if err != nil {
		return media.DownloadedMedia{}, classifyUploadError(err)
	}
	return got, nil
}

// DownloadVoice downloads an incoming voice note, using CDN filetype=15 when a
// voice CDN descriptor is available and falling back to CGI 128 downloadvoice.
func (c *AccountClient) DownloadVoice(ctx context.Context, serverMessageID uint64, totalLength uint32, cdnDesc *media.DownloadDescriptor) ([]byte, error) {
	if cdnDesc != nil && cdnDesc.FileID != "" && len(cdnDesc.AESKey) == 16 {
		d := *cdnDesc
		d.Voice = true
		d.Kind = media.MediaFile
		d.StrictSize = false
		got, err := c.DownloadMedia(ctx, d)
		if err == nil {
			return got.Bytes, nil
		}
		if serverMessageID == 0 || totalLength == 0 {
			return nil, err
		}
	}
	if serverMessageID == 0 || totalLength == 0 || totalLength > wire.MaxVoiceMessageBytes {
		return nil, ErrInvalidQuery
	}
	var out []byte
	var offset uint32
	for offset < totalLength {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, err := c.downloadVoiceChunk(ctx, serverMessageID, totalLength, offset)
		if err != nil {
			return nil, err
		}
		if len(chunk.Bytes) == 0 {
			break
		}
		out = append(out, chunk.Bytes...)
		if chunk.NextOffset <= offset {
			break
		}
		offset = chunk.NextOffset
		if chunk.Complete {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty voice download")
	}
	return out, nil
}

func (c *AccountClient) downloadVoiceChunk(ctx context.Context, serverMessageID uint64, totalLength, offset uint32) (wire.VoiceChunk, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return wire.VoiceChunk{}, ErrAccountStopped
	}
	request, err := wire.VoiceDownloadRequest(&c.state.Device, c.state.UIN, serverMessageID, totalLength, offset)
	if err != nil {
		return wire.VoiceChunk{}, err
	}
	reply, err := c.rpc(ctx, 128, "/cgi-bin/micromsg-bin/downloadvoice", request)
	if err != nil {
		return wire.VoiceChunk{}, translateAccountError(err)
	}
	chunk, err := wire.DecodeVoiceDownload(reply, serverMessageID, totalLength, offset)
	if err != nil {
		return wire.VoiceChunk{}, translateAccountError(err)
	}
	return chunk, nil
}

// SendLargeFile reserves a large-file slot (CGI 6691), uploads via the 4-phase
// safe CDN path, and submits CGI 222 sendappmsg with outer field 6=7.
func (c *AccountClient) SendLargeFile(ctx context.Context, destination, fileName string, data []byte, opts SendAppOptions) (FileSendResult, error) {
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

	prepared, err := media.NewPreparedLargeUpload(data, fileName, destination)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	reservation, err := c.reserveFileUpload(ctx, destination, opts.IdempotencyKey, fileName, uint64(prepared.PlaintextBytes), prepared.MD5)
	if err != nil {
		return FileSendResult{}, err
	}
	cfg, err := c.LargeCDNConfig(ctx, wire.LargeCDNUpload)
	if err != nil {
		if errors.Is(err, ErrAccountStopped) || isServiceRejected(err) {
			return FileSendResult{}, err
		}
		return FileSendResult{}, wrapMediaUpload(err)
	}
	uploader, err := c.mediaFactory(toWireCDNConfig(cfg), 60*time.Second)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	largeUp, ok := uploader.(largeFileUploader)
	if !ok {
		return FileSendResult{}, fmt.Errorf("%w: large-file CDN uploader unavailable", ErrMediaUpload)
	}
	taskID := randomTaskID()
	uploaded, err := largeUp.UploadLargeFile(ctx, prepared, taskID)
	if err != nil {
		return FileSendResult{}, classifyUploadError(err)
	}
	content, err := media.FileXMLWithReservation(sender, prepared, uploaded, &reservation)
	if err != nil {
		return FileSendResult{}, wrapMediaUpload(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return FileSendResult{}, ErrAccountStopped
	}
	request, err := wire.FileSendRequestWithSize(&c.state.Device, c.state.UIN, c.state.OwnUsername,
		destination, content, opts.IdempotencyKey, prepared.MD5, createdAt, true)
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

func (c *AccountClient) reserveFileUpload(ctx context.Context, destination, progressClientID, fileName string, plaintextBytes uint64, md5Hex string) (wire.FileUploadReservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return wire.FileUploadReservation{}, ErrAccountStopped
	}
	request, err := wire.FileUploadReservationRequest(&c.state.Device, c.state.UIN,
		destination, progressClientID, fileName, plaintextBytes, md5Hex)
	if err != nil {
		return wire.FileUploadReservation{}, wrapMediaUpload(err)
	}
	reply, err := c.rpc(ctx, 6691, "/cgi-bin/micromsg-bin/sendfileuploadmsg", request)
	if err != nil {
		return wire.FileUploadReservation{}, translateAccountError(err)
	}
	res, err := wire.DecodeFileUploadReservation(reply)
	if err != nil {
		return wire.FileUploadReservation{}, translateAccountError(err)
	}
	return res, nil
}

// SendVideo prepares and uploads an MP4/MOV video plus JPEG thumbnail to CDN
// and submits CGI 149 /cgi-bin/micromsg-bin/uploadvideo once.
func (c *AccountClient) SendVideo(ctx context.Context, destination, fileName string, data []byte, opts SendVideoOptions) (VideoSendResult, error) {
	if opts.IdempotencyKey == "" {
		return VideoSendResult{}, errors.New("idempotency key is required")
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return VideoSendResult{}, ErrAccountStopped
	}
	c.mu.Unlock()

	prepared, err := media.NewPreparedVideo(data, fileName, destination, opts.Thumbnail, opts.PlaySeconds)
	if err != nil {
		return VideoSendResult{}, wrapMediaUpload(err)
	}
	cfg, err := c.CDNConfig(ctx)
	if err != nil {
		if errors.Is(err, ErrAccountStopped) || isServiceRejected(err) {
			return VideoSendResult{}, err
		}
		return VideoSendResult{}, wrapMediaUpload(err)
	}
	uploader, err := c.mediaFactory(toWireCDNConfig(cfg), 30*time.Second)
	if err != nil {
		return VideoSendResult{}, wrapMediaUpload(err)
	}
	vup, ok := uploader.(videoUploader)
	if !ok {
		return VideoSendResult{}, fmt.Errorf("%w: video CDN uploader unavailable", ErrMediaUpload)
	}
	uploaded, err := vup.UploadVideo(ctx, prepared)
	if err != nil {
		return VideoSendResult{}, classifyUploadError(err)
	}
	content, err := media.VideoXML(prepared, uploaded)
	if err != nil {
		return VideoSendResult{}, wrapMediaUpload(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return VideoSendResult{}, ErrAccountStopped
	}
	request, err := wire.VideoSendRequest(&c.state.Device, c.state.UIN, c.state.OwnUsername, wire.VideoSendParams{
		Destination: destination,
		ClientID:    opts.IdempotencyKey,
		PlaySeconds: prepared.PlaySeconds,
		VideoFileID: uploaded.Video.FileID,
		VideoAESKey: prepared.Video.AESKey,
		VideoMD5:    prepared.Video.MD5,
		VideoBytes:  prepared.Video.PlaintextBytes,
		ThumbFileID: uploaded.Thumbnail.FileID,
		ThumbAESKey: prepared.Thumbnail.AESKey,
		ThumbBytes:  prepared.Thumbnail.PlaintextBytes,
		ThumbWidth:  prepared.ThumbWidth,
		ThumbHeight: prepared.ThumbHeight,
	})
	if err != nil {
		return VideoSendResult{}, wrapMediaUpload(err)
	}
	reply, err := c.rpc(ctx, 149, "/cgi-bin/micromsg-bin/uploadvideo", request)
	if err != nil {
		return VideoSendResult{}, translateAccountError(err)
	}
	result, err := wire.DecodeVideoSend(reply, opts.IdempotencyKey)
	if err != nil {
		return VideoSendResult{}, translateAccountError(err)
	}
	return VideoSendResult{
		AppSendResult: convertAppSendResult(result),
		Content:       content,
	}, nil
}

// SendVoice validates a SILK v3 stream and submits it via multi-range CGI 127
// /cgi-bin/micromsg-bin/uploadvoice without blind retries.
func (c *AccountClient) SendVoice(ctx context.Context, destination string, encoded []byte, durationMS uint32, opts SendAppOptions) (VoiceSendResult, error) {
	if opts.IdempotencyKey == "" {
		return VoiceSendResult{}, errors.New("idempotency key is required")
	}
	createdAt := opts.CreatedAt
	if createdAt == 0 {
		createdAt = uint32(time.Now().Unix())
	}
	normalized, validatedMS, err := media.NormalizeSILKForUpload(encoded)
	if err != nil {
		return VoiceSendResult{}, wrapMediaUpload(err)
	}
	if durationMS == 0 {
		durationMS = validatedMS
	}
	if durationMS > wire.MaxVoiceNoteMS {
		return VoiceSendResult{}, fmt.Errorf("%w: voice duration exceeds 60s", ErrMediaUpload)
	}
	upload, err := wire.NewVoiceUpload(destination, opts.IdempotencyKey, createdAt, durationMS, normalized)
	if err != nil {
		return VoiceSendResult{}, wrapMediaUpload(err)
	}
	xmlContent, err := media.VoiceXML(len(normalized), durationMS)
	if err != nil {
		return VoiceSendResult{}, wrapMediaUpload(err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return VoiceSendResult{}, ErrAccountStopped
	}
	for {
		if err := ctx.Err(); err != nil {
			return VoiceSendResult{}, err
		}
		request, err := upload.Request(&c.state.Device, c.state.UIN, c.state.OwnUsername)
		if err != nil {
			return VoiceSendResult{}, err
		}
		reply, err := c.rpc(ctx, 127, "/cgi-bin/micromsg-bin/uploadvoice", request)
		if err != nil {
			return VoiceSendResult{}, translateAccountError(err)
		}
		done, err := upload.AcceptReply(reply)
		if err != nil {
			return VoiceSendResult{}, translateAccountError(err)
		}
		if done != nil {
			return VoiceSendResult{
				AppSendResult: AppSendResult{
					Accepted:        done.Accepted,
					ServiceCode:     done.ServiceCode,
					ServerMessageID: cloneStringPtr(done.ServerMessageID),
					ClientIDMatches: done.ClientIDMatches,
				},
				NeedsReview: done.NeedsReview,
				Content:     xmlContent,
			}, nil
		}
	}
}

func randomTaskID() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	v := binary.LittleEndian.Uint64(b[:])
	if v == 0 {
		return 1
	}
	return v
}
