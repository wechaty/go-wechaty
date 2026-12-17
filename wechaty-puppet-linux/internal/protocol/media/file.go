package media

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const maxFileXMLBytes = 256 << 10

// FileXML renders the subtype-6 app-message content for one uploaded ordinary
// file. The caller supplies all metadata; no remote fetch is performed.
func FileXML(sender string, prepared *PreparedUpload, uploaded UploadedFile) (string, error) {
	return FileXMLWithReservation(sender, prepared, uploaded, nil)
}

// FileXMLWithReservation renders the subtype-6 app-message content for one
// uploaded ordinary or large file, attaching reservation metadata when present.
func FileXMLWithReservation(sender string, prepared *PreparedUpload, uploaded UploadedFile, reservation *wire.FileUploadReservation) (string, error) {
	if prepared == nil || prepared.PlaintextBytes == 0 || len(prepared.AESKey) != 16 {
		return "", errors.New("invalid file upload")
	}
	if reservation != nil {
		if err := reservation.Validate(); err != nil {
			return "", err
		}
		if (prepared.Kind != MediaFile && prepared.Kind != MediaLargeFile) ||
			int(prepared.PlaintextBytes) > MaxLargeFileBytes {
			return "", errors.New("invalid file upload")
		}
	} else if prepared.Kind != MediaFile || int(prepared.PlaintextBytes) > MaxNativeUploadBytes {
		return "", errors.New("invalid file upload")
	}
	if err := validUploadName(prepared.FileName); err != nil {
		return "", err
	}
	if sender == "" || len(sender) > 1024 || !utf8.ValidString(sender) {
		return "", errors.New("invalid file sender")
	}
	for _, r := range sender {
		if unicode.IsControl(r) {
			return "", errors.New("invalid file sender")
		}
	}
	if uploaded.FileID == "" || len(uploaded.FileID) > 8192 || !utf8.ValidString(uploaded.FileID) {
		return "", errors.New("invalid file identifier")
	}
	for _, r := range uploaded.FileID {
		if unicode.IsControl(r) {
			return "", errors.New("invalid file identifier")
		}
	}
	if !hex32(prepared.MD5) || !hex32(uploaded.MD5) ||
		!strings.EqualFold(prepared.MD5, uploaded.MD5) {
		return "", errors.New("invalid file MD5")
	}
	extension := fileExtension(prepared.FileName)
	aesKeyHex := hex.EncodeToString(prepared.AESKey)
	attachID := ""
	encryVer := "1"
	if reservation != nil {
		attachID = "@cdn_" + uploaded.FileID + "_" + aesKeyHex + "_1"
		encryVer = "0"
	}
	var builder strings.Builder
	builder.WriteString(`<appmsg appid="" sdkver="0">`)
	writeTag(&builder, "title", prepared.FileName)
	writeTag(&builder, "des", "")
	writeTag(&builder, "action", "")
	writeTag(&builder, "type", "6")
	writeTag(&builder, "showtype", "0")
	writeTag(&builder, "soundtype", "0")
	writeTag(&builder, "mediatagname", "")
	writeTag(&builder, "messageext", "")
	writeTag(&builder, "messageaction", "")
	writeTag(&builder, "content", "")
	writeTag(&builder, "contentattr", "0")
	writeTag(&builder, "url", "")
	writeTag(&builder, "lowurl", "")
	writeTag(&builder, "dataurl", "")
	writeTag(&builder, "lowdataurl", "")
	builder.WriteString("<appattach>")
	writeTag(&builder, "totallen", strconvUint(uint64(prepared.PlaintextBytes)))
	writeTag(&builder, "attachid", attachID)
	writeTag(&builder, "emoticonmd5", "")
	writeTag(&builder, "fileext", extension)
	writeTag(&builder, "cdnattachurl", uploaded.FileID)
	writeTag(&builder, "aeskey", aesKeyHex)
	writeTag(&builder, "encryver", encryVer)
	if reservation != nil {
		writeTag(&builder, "overwrite_newmsgid", strconvUint(reservation.OverwriteNewMsgID))
		writeTag(&builder, "fileuploadtoken", reservation.FileUploadToken)
	}
	builder.WriteString("</appattach>")
	writeTag(&builder, "extinfo", "")
	writeTag(&builder, "sourceusername", "")
	writeTag(&builder, "sourcedisplayname", "")
	writeTag(&builder, "thumburl", "")
	writeTag(&builder, "md5", strings.ToLower(prepared.MD5))
	writeTag(&builder, "statextstr", "")
	builder.WriteString("</appmsg>")
	writeTag(&builder, "fromusername", sender)
	if builder.Len() > maxFileXMLBytes {
		return "", errors.New("file XML exceeds limit")
	}
	return builder.String(), nil
}

func fileExtension(name string) string {
	index := strings.LastIndexByte(name, '.')
	if index <= 0 || index == len(name)-1 {
		return ""
	}
	return name[index+1:]
}

func hex32(value string) bool { return hexDigits(value, 32) }

func hexDigits(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			continue
		}
		return false
	}
	return true
}

var fileXMLReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)

func writeTag(builder *strings.Builder, name, value string) {
	builder.WriteByte('<')
	builder.WriteString(name)
	builder.WriteByte('>')
	builder.WriteString(fileXMLReplacer.Replace(value))
	builder.WriteString("</")
	builder.WriteString(name)
	builder.WriteByte('>')
}

func strconvUint(value uint64) string {
	var buf [20]byte
	if value == 0 {
		return "0"
	}
	index := len(buf)
	for value > 0 {
		index--
		buf[index] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[index:])
}
