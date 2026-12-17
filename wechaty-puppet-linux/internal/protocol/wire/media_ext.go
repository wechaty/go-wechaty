package wire

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	// VoiceDownloadChunkBytes is the CGI 128 downloadvoice chunk ceiling.
	VoiceDownloadChunkBytes = 32 * 1024
	// VoiceUploadChunkBytes is the CGI 127 uploadvoice chunk ceiling.
	VoiceUploadChunkBytes = 32 * 1024
	// MaxVoiceMessageBytes matches upstream MAX_MESSAGE_BYTES for voice download.
	MaxVoiceMessageBytes = 16 * 1024 * 1024
	// MaxVoiceNoteBytes is the bounded 60-second SILK upload ceiling (256 KiB).
	MaxVoiceNoteBytes = 256 * 1024
	// MaxVoiceNoteMS is the 60-second voice note duration limit.
	MaxVoiceNoteMS = 60_000
	// MaxReservedFileBytes is the large-file reservation ceiling (512 MiB).
	MaxReservedFileBytes = 512 * 1024 * 1024
)

// ErrVoiceCancelled reports a terminal CancelFlag=1 on CGI 128 downloadvoice.
var ErrVoiceCancelled = errors.New("voice_cancelled")

// VoiceChunk is one decoded CGI 128 downloadvoice reply chunk.
type VoiceChunk struct {
	Offset         uint32
	NextOffset     uint32
	TotalLength    uint32
	Complete       bool
	Bytes          []byte
	EchoedServerID string
	OffsetMatches  bool
}

func voiceRange(total, offset uint32) (uint32, error) {
	if total == 0 || total > MaxVoiceMessageBytes || offset >= total {
		return 0, errors.New("invalid voice range")
	}
	rem := total - offset
	if rem > VoiceDownloadChunkBytes {
		rem = VoiceDownloadChunkBytes
	}
	return rem, nil
}

// VoiceDownloadRequest builds CGI 128 /cgi-bin/micromsg-bin/downloadvoice.
func VoiceDownloadRequest(profile *DeviceProfile, uin uint32, serverID uint64, total, offset uint32) ([]byte, error) {
	if serverID == 0 {
		return nil, errors.New("missing voice server ID")
	}
	length, err := voiceRange(total, offset)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Uint(1, 0),
		protobuf.Uint(2, uint64(offset)),
		protobuf.Uint(3, uint64(length)),
		protobuf.Bytes(5, base),
		protobuf.Uint(6, serverID),
	)
}

// DecodeVoiceDownload decodes one CGI 128 downloadvoice reply chunk.
func DecodeVoiceDownload(input []byte, serverID uint64, total, offset uint32) (VoiceChunk, error) {
	if _, err := voiceRange(total, offset); err != nil {
		return VoiceChunk{}, err
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return VoiceChunk{}, err
	}
	baseRaw, err := protobuf.Data(fields, 9)
	if err != nil {
		return VoiceChunk{}, err
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		return VoiceChunk{}, err
	}
	codeRaw, err := protobuf.Scalar(base, 1)
	if err != nil {
		return VoiceChunk{}, err
	}
	if err := checkCode("voice", int32(uint32(codeRaw))); err != nil {
		return VoiceChunk{}, err
	}
	if cancel, ok, err := protobuf.OptionalScalar(fields, 10); err == nil && ok && cancel == 1 {
		return VoiceChunk{}, ErrVoiceCancelled
	}
	var payload []byte
	if bufRaw, ok, err := protobuf.OptionalData(fields, 7); err != nil {
		return VoiceChunk{}, err
	} else if ok {
		inner, err := protobuf.Decode(bufRaw)
		if err != nil {
			return VoiceChunk{}, err
		}
		if raw, ok, err := protobuf.OptionalData(inner, 2); err != nil {
			return VoiceChunk{}, err
		} else if ok {
			payload = append([]byte(nil), raw...)
		}
	}
	if len(payload) > MaxVoiceMessageBytes {
		return VoiceChunk{}, errors.New("voice response length invalid")
	}
	echoed := ""
	if v, ok, err := protobuf.OptionalScalar(fields, 11); err != nil {
		return VoiceChunk{}, errors.New("invalid voice server ID echo")
	} else if ok && v != 0 {
		if v != serverID {
			return VoiceChunk{}, errors.New("foreign voice server ID")
		}
		echoed = stringifyUint(v)
	}
	chunkLen := uint64(len(payload))
	nextOffset := uint64(offset) + chunkLen
	if nextOffset > MaxVoiceMessageBytes {
		return VoiceChunk{}, errors.New("voice chunk overflow")
	}
	offsetMatches := true
	if v, ok, err := protobuf.OptionalScalar(fields, 2); err != nil {
		offsetMatches = false
	} else if ok {
		offsetMatches = v == uint64(offset)
	}
	totalOut := total
	if uint32(nextOffset) > totalOut {
		totalOut = uint32(nextOffset)
	}
	return VoiceChunk{
		Offset:         offset,
		NextOffset:     uint32(nextOffset),
		TotalLength:    totalOut,
		Complete:       len(payload) > 0 && uint32(nextOffset) >= total,
		Bytes:          payload,
		EchoedServerID: echoed,
		OffsetMatches:  offsetMatches,
	}, nil
}

// VoiceUpload tracks one multi-range CGI 127 uploadvoice state machine.
type VoiceUpload struct {
	destination string
	clientID    string
	createdAt   uint32
	durationMS  uint32
	encoded     []byte
	offset      int
	serverMsgID uint32
	hasServerID bool
	newMsgID    uint64
	hasNewMsgID bool
}

// NewVoiceUpload validates a WeChat-prefixed SILK v3 stream and initializes a
// multi-range CGI 127 uploadvoice state machine.
func NewVoiceUpload(destination, clientID string, createdAt, durationMS uint32, encoded []byte) (*VoiceUpload, error) {
	if _, err := text(destination, 512, false); err != nil {
		return nil, err
	}
	if _, err := text(clientID, 128, false); err != nil {
		return nil, err
	}
	if len(clientID) < 16 {
		return nil, errors.New("invalid voice client ID")
	}
	for i := 0; i < len(clientID); i++ {
		b := clientID[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '_' || b == '-' {
			continue
		}
		return nil, errors.New("invalid voice client ID")
	}
	if createdAt == 0 || durationMS == 0 || durationMS > MaxVoiceNoteMS ||
		len(encoded) < 12 || len(encoded) > MaxVoiceNoteBytes ||
		encoded[0] != 2 || string(encoded[1:10]) != "#!SILK_V3" {
		return nil, errors.New("unsupported bounded SILK voice profile")
	}
	return &VoiceUpload{
		destination: destination,
		clientID:    clientID,
		createdAt:   createdAt,
		durationMS:  durationMS,
		encoded:     append([]byte(nil), encoded...),
	}, nil
}

// IsFinal reports whether the next Request carries the final range (endflag=1).
func (v *VoiceUpload) IsFinal() bool {
	end := v.offset + VoiceUploadChunkBytes
	if end > len(v.encoded) {
		end = len(v.encoded)
	}
	return end == len(v.encoded)
}

// Request builds the next CGI 127 uploadvoice protobuf request.
func (v *VoiceUpload) Request(profile *DeviceProfile, uin uint32, ownUsername string) ([]byte, error) {
	own, err := text(ownUsername, 256, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	end := v.offset + VoiceUploadChunkBytes
	if end > len(v.encoded) {
		end = len(v.encoded)
	}
	chunk := v.encoded[v.offset:end]
	client := []byte(v.clientID)
	endFlag := uint64(0)
	if end == len(v.encoded) {
		endFlag = 1
	}
	parts := [][]byte{
		protobuf.Bytes(1, own),
		protobuf.Bytes(2, []byte(v.destination)),
		protobuf.Uint(3, uint64(v.offset)),
		protobuf.Uint(4, uint64(len(chunk))),
		protobuf.Bytes(5, client),
	}
	if v.hasServerID {
		parts = append(parts, protobuf.Uint(6, uint64(v.serverMsgID)))
	}
	parts = append(parts,
		protobuf.Uint(7, uint64(v.durationMS)),
		protobuf.Bytes(8, protobuf.Buffer(chunk)),
		protobuf.Uint(9, endFlag),
		protobuf.Bytes(10, base),
		protobuf.Uint(11, 0),
		protobuf.Uint(13, 4),
		protobuf.Uint(15, 0),
		protobuf.Uint(16, 0),
		protobuf.Uint(17, uint64(v.createdAt)),
	)
	if v.offset == 0 {
		parts = append(parts, protobuf.Bytes(18, protobuf.Buffer(client)))
	}
	parts = append(parts, protobuf.Bytes(21, nil))
	return protobuf.Message(parts...)
}

// VoiceSendResult is one decoded final CGI 127 uploadvoice result.
type VoiceSendResult struct {
	Accepted        bool
	NeedsReview     bool
	ServiceCode     int32
	ServerMessageID *string
	ClientIDMatches bool
}

// AcceptReply advances the upload state machine with one CGI 127 reply.
// Returns (nil, nil) when another range must be sent, or (result, nil) on
// final completion or rejection.
func (v *VoiceUpload) AcceptReply(input []byte) (*VoiceSendResult, error) {
	continued := v.offset > 0
	if v.IsFinal() {
		res, err := DecodeVoiceSend(input, v.clientID)
		if err != nil {
			return nil, err
		}
		changed := v.hasNewMsgID && (res.ServerMessageID == nil || *res.ServerMessageID != stringifyUint(v.newMsgID))
		if (continued && !res.Accepted) || changed {
			res.Accepted = false
			res.NeedsReview = true
		}
		return &res, nil
	}
	fields, code, err := decodeVoiceReplyFields(input)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return &VoiceSendResult{
			Accepted:    false,
			NeedsReview: continued,
			ServiceCode: code,
		}, nil
	}
	for _, n := range []uint32{3, 4, 5, 7, 8, 9} {
		val, ok, err := protobuf.OptionalScalar(fields, n)
		if err != nil {
			return nil, err
		}
		if ok && val > math.MaxUint32 {
			return nil, errors.New("invalid voice upload progress scalar")
		}
	}
	if endFlag, ok, _ := protobuf.OptionalScalar(fields, 9); ok && endFlag != 0 {
		return nil, errors.New("voice upload ended before its last range")
	}
	if id, ok, _ := protobuf.OptionalScalar(fields, 7); ok && id != 0 {
		if v.hasServerID && uint64(v.serverMsgID) != id {
			return nil, errors.New("voice upload message ID changed")
		}
		v.serverMsgID = uint32(id)
		v.hasServerID = true
	}
	if id, ok, _ := protobuf.OptionalScalar(fields, 12); ok && id != 0 {
		if v.hasNewMsgID && v.newMsgID != id {
			return nil, errors.New("voice upload new message ID changed")
		}
		v.newMsgID = id
		v.hasNewMsgID = true
	}
	end := v.offset + VoiceUploadChunkBytes
	if end > len(v.encoded) {
		end = len(v.encoded)
	}
	v.offset = end
	return nil, nil
}

func decodeVoiceReplyFields(input []byte) ([]protobuf.Field, int32, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return nil, 0, err
	}
	for _, f := range fields {
		switch f.Number {
		case 1, 2, 6, 10:
			if f.Value.Type != protobuf.BytesValue {
				return nil, 0, errors.New("invalid voice response field")
			}
		case 3, 4, 5, 7, 8, 9, 11, 12, 13:
			if f.Value.Type != protobuf.VarintValue {
				return nil, 0, errors.New("invalid voice response field")
			}
		}
	}
	baseRaw, err := protobuf.Data(fields, 10)
	if err != nil {
		return nil, 0, err
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		return nil, 0, err
	}
	codeRaw, err := protobuf.Scalar(base, 1)
	if err != nil {
		return nil, 0, err
	}
	return fields, int32(uint32(codeRaw)), nil
}

// DecodeVoiceSend decodes the final CGI 127 uploadvoice reply.
func DecodeVoiceSend(input []byte, clientID string) (VoiceSendResult, error) {
	fields, code, err := decodeVoiceReplyFields(input)
	if err != nil {
		return VoiceSendResult{}, err
	}
	if code != 0 {
		return VoiceSendResult{ServiceCode: code}, nil
	}
	for _, n := range []uint32{3, 4, 5, 7, 8, 9} {
		val, err := protobuf.Scalar(fields, n)
		if err != nil || val > math.MaxUint32 {
			return VoiceSendResult{}, errors.New("invalid voice send response")
		}
	}
	id, err := protobuf.Scalar(fields, 12)
	if err != nil || id == 0 {
		return VoiceSendResult{}, errors.New("accepted voice response has no server ID")
	}
	matches := 0
	for _, n := range []uint32{1, 2, 6} {
		raw, ok, err := protobuf.OptionalData(fields, n)
		if err != nil {
			return VoiceSendResult{}, err
		}
		if !ok {
			continue
		}
		if !utf8.Valid(raw) {
			return VoiceSendResult{}, errors.New("invalid voice response text")
		}
		if string(raw) == clientID {
			matches++
		}
	}
	serverID := stringifyUint(id)
	return VoiceSendResult{
		Accepted:        matches == 1,
		NeedsReview:     matches != 1,
		ServerMessageID: &serverID,
		ClientIDMatches: matches == 1,
	}, nil
}

// VideoSendParams holds validated CDN metadata for CGI 149 uploadvideo.
type VideoSendParams struct {
	Destination string
	ClientID    string
	PlaySeconds uint32
	VideoFileID string
	VideoAESKey []byte
	VideoMD5    string
	VideoBytes  uint32
	ThumbFileID string
	ThumbAESKey []byte
	ThumbBytes  uint32
	ThumbWidth  uint32
	ThumbHeight uint32
}

// VideoSendRequest builds CGI 149 /cgi-bin/micromsg-bin/uploadvideo.
func VideoSendRequest(profile *DeviceProfile, uin uint32, ownUsername string, params VideoSendParams) ([]byte, error) {
	own, err := text(ownUsername, 256, false)
	if err != nil {
		return nil, err
	}
	dest, err := text(params.Destination, 512, false)
	if err != nil {
		return nil, err
	}
	cid, err := text(params.ClientID, 1024, false)
	if err != nil {
		return nil, err
	}
	if params.PlaySeconds == 0 || params.VideoBytes == 0 || params.ThumbBytes == 0 ||
		params.ThumbWidth == 0 || params.ThumbHeight == 0 ||
		params.ThumbWidth > 8192 || params.ThumbHeight > 8192 ||
		len(params.VideoAESKey) != 16 || len(params.ThumbAESKey) != 16 ||
		!validHex32(params.VideoMD5) {
		return nil, errors.New("invalid video send parameters")
	}
	videoID, err := text(params.VideoFileID, 8192, false)
	if err != nil {
		return nil, err
	}
	thumbID, err := text(params.ThumbFileID, 8192, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, cid),
		protobuf.Bytes(3, own),
		protobuf.Bytes(4, dest),
		protobuf.Uint(5, uint64(params.ThumbBytes)),
		protobuf.Uint(6, 0),
		protobuf.Bytes(7, protobuf.Buffer(nil)),
		protobuf.Uint(8, uint64(params.VideoBytes)),
		protobuf.Uint(9, 0),
		protobuf.Bytes(10, protobuf.Buffer(nil)),
		protobuf.Uint(11, uint64(params.PlaySeconds)),
		protobuf.Uint(12, 1),
		protobuf.Uint(13, 0),
		protobuf.Uint(14, 0),
		protobuf.Bytes(15, nil),
		protobuf.Bytes(16, videoID),
		protobuf.Bytes(17, []byte(hex.EncodeToString(params.VideoAESKey))),
		protobuf.Int32(18, 1),
		protobuf.Bytes(19, thumbID),
		protobuf.Int32(20, int32(params.ThumbBytes)),
		protobuf.Int32(21, int32(params.ThumbHeight)),
		protobuf.Int32(22, int32(params.ThumbWidth)),
		protobuf.Bytes(23, []byte(hex.EncodeToString(params.ThumbAESKey))),
		protobuf.Bytes(26, []byte(strings.ToLower(params.VideoMD5))),
		protobuf.Bytes(37, nil),
		protobuf.Uint(38, 0),
	)
}

// DecodeVideoSend decodes a CGI 149 uploadvideo reply.
func DecodeVideoSend(input []byte, clientID string) (AppSendResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return AppSendResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return AppSendResult{}, err
	}
	if code != 0 {
		return AppSendResult{ServiceCode: code}, nil
	}
	for _, n := range []uint32{3, 4, 5} {
		val, err := protobuf.Scalar(fields, n)
		if err != nil || val > math.MaxUint32 {
			return AppSendResult{}, errors.New("invalid video send response")
		}
	}
	id, err := protobuf.Scalar(fields, 6)
	if err != nil || id == 0 {
		return AppSendResult{}, errors.New("accepted video response has no server ID")
	}
	matches := false
	for _, n := range []uint32{2, 7, 8} {
		raw, ok, err := protobuf.OptionalData(fields, n)
		if err != nil {
			return AppSendResult{}, err
		}
		if !ok {
			continue
		}
		if !utf8.Valid(raw) {
			return AppSendResult{}, errors.New("invalid video response text")
		}
		if string(raw) == clientID {
			matches = true
		}
	}
	serverID := stringifyUint(id)
	return AppSendResult{
		Accepted:        true,
		ServerMessageID: &serverID,
		ClientIDMatches: matches,
	}, nil
}

// FileUploadReservation is the CGI 6691 sendfileuploadmsg receipt for large files.
type FileUploadReservation struct {
	FileUploadToken   string
	OverwriteNewMsgID uint64
}

// Validate validates the reservation token format matching upstream file_upload.rs.
func (r FileUploadReservation) Validate() error {
	if r.OverwriteNewMsgID == 0 || len(r.FileUploadToken) > 16*1024 {
		return errors.New("invalid file upload reservation")
	}
	if !strings.HasPrefix(r.FileUploadToken, "v1_") {
		return errors.New("unsupported file upload token")
	}
	encoded := strings.TrimPrefix(r.FileUploadToken, "v1_")
	if encoded == "" {
		return errors.New("unsupported file upload token")
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return errors.New("invalid file upload token")
	}
	return nil
}

// FileUploadReservationRequest builds CGI 6691 /cgi-bin/micromsg-bin/sendfileuploadmsg.
func FileUploadReservationRequest(profile *DeviceProfile, uin uint32, destination, progressClientID, fileName string, plaintextBytes uint64, md5Hex string) ([]byte, error) {
	dest, err := text(destination, 256, false)
	if err != nil {
		return nil, err
	}
	pid, err := text(progressClientID, 1024, false)
	if err != nil {
		return nil, err
	}
	if fileName == "" || len(fileName) > 255 || fileName == "." || fileName == ".." ||
		strings.ContainsAny(fileName, `/\`) || !utf8.ValidString(fileName) {
		return nil, errors.New("expected a single filename component")
	}
	for _, r := range fileName {
		if unicode.IsControl(r) {
			return nil, errors.New("expected a single filename component")
		}
	}
	if plaintextBytes == 0 || plaintextBytes > MaxReservedFileBytes || !validHex32(md5Hex) {
		return nil, errors.New("invalid reserved file metadata")
	}
	ext := ""
	if dot := strings.LastIndexByte(fileName, '.'); dot > 0 && dot < len(fileName)-1 {
		ext = fileName[dot+1:]
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	info, err := protobuf.Message(
		protobuf.Bytes(1, []byte(fileName)),
		protobuf.Bytes(2, []byte(ext)),
		protobuf.Bytes(3, []byte(strings.ToLower(md5Hex))),
		protobuf.Uint(4, plaintextBytes),
	)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, dest),
		protobuf.Bytes(3, pid),
		protobuf.Uint(4, 1),
		protobuf.Bytes(5, info),
		protobuf.Uint(7, 0),
		protobuf.Uint(12, 0),
	)
}

// DecodeFileUploadReservation decodes a CGI 6691 sendfileuploadmsg reply.
func DecodeFileUploadReservation(input []byte) (FileUploadReservation, error) {
	if len(input) > 64*1024 {
		return FileUploadReservation{}, errors.New("file upload reservation response too large")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return FileUploadReservation{}, err
	}
	baseRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		return FileUploadReservation{}, err
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		return FileUploadReservation{}, err
	}
	codeRaw, err := protobuf.Scalar(base, 1)
	if err != nil {
		return FileUploadReservation{}, err
	}
	if codeRaw != 0 {
		return FileUploadReservation{}, &ServiceRejected{
			Service: "file_upload_reservation",
			Code:    int32(uint32(codeRaw)),
		}
	}
	tokenRaw, err := protobuf.Data(fields, 2)
	if err != nil || !utf8.Valid(tokenRaw) {
		return FileUploadReservation{}, errors.New("invalid file upload reservation token")
	}
	msgID, err := protobuf.Scalar(fields, 3)
	if err != nil {
		return FileUploadReservation{}, err
	}
	res := FileUploadReservation{
		FileUploadToken:   string(tokenRaw),
		OverwriteNewMsgID: msgID,
	}
	if err := res.Validate(); err != nil {
		return FileUploadReservation{}, err
	}
	return res, nil
}

func validHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			continue
		}
		return false
	}
	return true
}
