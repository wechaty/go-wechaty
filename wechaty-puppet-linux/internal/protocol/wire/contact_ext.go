package wire

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	maxGroupQRImageBytes  = 2 * 1024 * 1024
	maxLabelEntries       = 4096
	maxLabelNameBytes     = 1024
	maxLabelNameUTF16     = 36
	maxLabelIDListBytes   = 64 * 1024
	newContactLabelID     = math.MaxUint32
	maxForwardAppMsgBytes = 512 * 1024
)

// RoomQRCode is one decoded CGI 168 getqrcode reply (image bytes and/or URL).
type RoomQRCode struct {
	Image []byte
	URL   string
}

// RoomQRCodeRequest builds CGI 168 /cgi-bin/micromsg-bin/getqrcode matching
// upstream group_detail.rs:group_qr_code_request.
func RoomQRCodeRequest(profile *DeviceProfile, uin uint32, roomID string) ([]byte, error) {
	if err := validGroupIdentity(roomID); err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte(roomID))),
		protobuf.Uint(3, 994),
		protobuf.Uint(4, 0),
	)
}

// DecodeRoomQRCode decodes a CGI 168 getqrcode reply (field 2 image, field 9 URL).
func DecodeRoomQRCode(input []byte) (RoomQRCode, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RoomQRCode{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return RoomQRCode{}, err
	}
	if err := checkCode("group_qr_code", code); err != nil {
		return RoomQRCode{}, err
	}
	var img []byte
	if buf, ok, err := protobuf.OptionalData(fields, 2); err != nil {
		return RoomQRCode{}, err
	} else if ok {
		img, err = protobuf.Unbuffer(buf)
		if err != nil {
			return RoomQRCode{}, err
		}
	}
	if len(img) > maxGroupQRImageBytes {
		return RoomQRCode{}, errors.New("group_qr_code_unavailable")
	}
	urlStr := ""
	if raw, ok, err := protobuf.OptionalData(fields, 9); err != nil {
		return RoomQRCode{}, err
	} else if ok {
		if !utf8.Valid(raw) {
			return RoomQRCode{}, errors.New("invalid group qr url")
		}
		urlStr = string(raw)
	}
	if len(img) == 0 && urlStr == "" {
		return RoomQRCode{}, errors.New("group_qr_code_unavailable")
	}
	return RoomQRCode{Image: img, URL: urlStr}, nil
}

// ContactCardProfile holds contact card metadata extracted from a ModContact record.
type ContactCardProfile struct {
	Username             string
	Nickname             string
	BigHeadURL           string
	SmallHeadURL         string
	Sex                  uint32
	AntispamTicket       string
	FullPY               string
	ShortPY              string
	Alias                string
	ImageStatus          uint32
	Scene                uint32
	Province             string
	City                 string
	Signature            string
	CertFlag             uint32
	CertInfo             string
	BrandIconURL         string
	BrandHomeURL         string
	BrandSubscriptConfig string
	BrandFlags           string
	RegionCode           string
	BizNameCardInfo      string
}

// DecodeContactCardProfile extracts contact-card fields from a raw ModContact
// protobuf message matching upstream contact_card.rs.
func DecodeContactCardProfile(rawModContact []byte) (ContactCardProfile, error) {
	if len(rawModContact) == 0 || len(rawModContact) > 16<<20 {
		return ContactCardProfile{}, errors.New("invalid ModContact size")
	}
	fields, err := protobuf.Decode(rawModContact)
	if err != nil {
		return ContactCardProfile{}, err
	}
	username, err := skStringField(fields, 1)
	if err != nil || username == "" || len(username) > 256 || hasControlOrSpace(username) {
		return ContactCardProfile{}, errors.New("invalid contact card username")
	}
	nickname, _ := skStringField(fields, 2)
	shortPY, _ := skStringField(fields, 3)
	fullPY, _ := skStringField(fields, 4)
	sex := optU32(fields, 5)
	imgFlag := optU32(fields, 9)
	province := cleanCardText(optStr(fields, 19), 256, false)
	city := cleanCardText(optStr(fields, 20), 256, false)
	sig := cleanCardText(optStr(fields, 21), 4096, true)
	hasHD := optU32(fields, 23)
	certFlag := optU32(fields, 24)
	certInfo := cleanCardText(optStr(fields, 25), 4096, true)
	alias := cleanCardText(optStr(fields, 30), 256, false)
	country := cleanCardText(optStr(fields, 38), 128, false)
	bigHead := cleanCardText(optStr(fields, 39), 4096, false)
	smallHead := cleanCardText(optStr(fields, 40), 4096, false)

	brandFlags := ""
	brandIcon := ""
	if rawCustom, ok, err := protobuf.OptionalData(fields, 42); err == nil && ok {
		if custom, err := protobuf.Decode(rawCustom); err == nil {
			if fl := optU32(custom, 1); fl > 0 {
				brandFlags = strconv.FormatUint(uint64(fl), 10)
			}
			brandIcon = cleanCardText(optStr(custom, 4), 4096, false)
		}
	}
	imageStatus := imgFlag
	if imageStatus == 0 && (hasHD > 0 || bigHead != "" || smallHead != "") {
		imageStatus = 3
	}
	var regionParts []string
	for _, p := range []string{country, province, city} {
		if p != "" {
			regionParts = append(regionParts, p)
		}
	}
	return ContactCardProfile{
		Username:     username,
		Nickname:     cleanCardText(nickname, 4096, false),
		BigHeadURL:   bigHead,
		SmallHeadURL: smallHead,
		Sex:          sex,
		FullPY:       cleanCardText(fullPY, 512, false),
		ShortPY:      cleanCardText(shortPY, 512, false),
		Alias:        alias,
		ImageStatus:  imageStatus,
		Scene:        17,
		Province:     province,
		City:         city,
		Signature:    sig,
		CertFlag:     certFlag,
		CertInfo:     certInfo,
		BrandIconURL: brandIcon,
		BrandFlags:   brandFlags,
		RegionCode:   strings.Join(regionParts, "_"),
	}, nil
}

// ContactCardXML serializes a ContactCardProfile into the type-42 <msg .../> XML.
func ContactCardXML(p ContactCardProfile) (string, error) {
	if p.Username == "" || len(p.Username) > 256 || hasControlOrSpace(p.Username) {
		return "", errors.New("invalid contact card username")
	}
	if strings.HasSuffix(p.Username, "@openim") || strings.HasSuffix(p.Username, "@kefu.openim") {
		return "", errors.New("OpenIM contact cards are not supported")
	}
	scene := p.Scene
	if scene == 0 {
		scene = 17
	}
	attrs := [][2]string{
		{"bigheadimgurl", p.BigHeadURL},
		{"smallheadimgurl", p.SmallHeadURL},
		{"username", p.Username},
		{"nickname", p.Nickname},
		{"sex", strconv.FormatUint(uint64(p.Sex), 10)},
		{"antispamticket", p.AntispamTicket},
		{"fullpy", p.FullPY},
		{"shortpy", p.ShortPY},
		{"alias", p.Alias},
		{"imagestatus", strconv.FormatUint(uint64(p.ImageStatus), 10)},
		{"scene", strconv.FormatUint(uint64(scene), 10)},
		{"province", p.Province},
		{"city", p.City},
		{"sign", p.Signature},
		{"certflag", strconv.FormatUint(uint64(p.CertFlag), 10)},
		{"certinfo", p.CertInfo},
		{"brandIconUrl", p.BrandIconURL},
		{"brandHomeUrl", p.BrandHomeURL},
		{"brandSubscriptConfigUrl", p.BrandSubscriptConfig},
		{"brandFlags", p.BrandFlags},
		{"regionCode", p.RegionCode},
		{"biznamecardinfo", p.BizNameCardInfo},
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\"?>\n<msg")
	for _, kv := range attrs {
		b.WriteByte(' ')
		b.WriteString(kv[0])
		b.WriteString(`="`)
		b.WriteString(announcementXMLReplacer.Replace(kv[1]))
		b.WriteByte('"')
	}
	b.WriteString(" />")
	out := b.String()
	if len(out) > 64*1024 {
		return "", errors.New("contact card XML exceeds bound")
	}
	return out, nil
}

// LocationXML renders a validated static location pin XML for type-48 CGI 522.
func LocationXML(lat, lng float64, name, address string, scale int32) (string, error) {
	if math.IsNaN(lat) || math.IsInf(lat, 0) || lat < -90 || lat > 90 ||
		math.IsNaN(lng) || math.IsInf(lng, 0) || lng < -180 || lng > 180 {
		return "", errors.New("invalid location coordinates")
	}
	for _, s := range []string{name, address} {
		if len(s) > 4096 || !utf8.ValidString(s) {
			return "", errors.New("invalid location text")
		}
		for _, r := range s {
			if unicode.IsControl(r) {
				return "", errors.New("invalid location text")
			}
		}
	}
	if scale == 0 {
		scale = 15
	}
	var b strings.Builder
	b.WriteString(`<msg><location x="`)
	b.WriteString(strconv.FormatFloat(lat, 'f', 6, 64))
	b.WriteString(`" y="`)
	b.WriteString(strconv.FormatFloat(lng, 'f', 6, 64))
	b.WriteString(`" scale="`)
	b.WriteString(strconv.FormatInt(int64(scale), 10))
	b.WriteString(`" label="`)
	b.WriteString(announcementXMLReplacer.Replace(address))
	b.WriteString(`" maptype="0" poiname="`)
	b.WriteString(announcementXMLReplacer.Replace(name))
	b.WriteString(`" /></msg>`)
	return b.String(), nil
}

// TypedSendRequest builds CGI 522 /cgi-bin/micromsg-bin/newsendmsg for a given
// message type (e.g. 42 contact card, 48 location) matching upstream wire.rs.
func TypedSendRequest(destination, content string, msgType, createdAt, clientID uint32, source string) ([]byte, error) {
	if createdAt == 0 || clientID == 0 || msgType == 0 {
		return nil, errors.New("invalid typed send parameters")
	}
	dest, err := text(destination, 256, false)
	if err != nil {
		return nil, err
	}
	body, err := text(content, 64*1024, false)
	if err != nil {
		return nil, err
	}
	fields := [][]byte{
		protobuf.Bytes(1, protobuf.Bytes(1, dest)),
		protobuf.Bytes(2, body),
		protobuf.Uint(3, uint64(msgType)),
		protobuf.Uint(4, uint64(createdAt)),
		protobuf.Uint(5, uint64(clientID)),
	}
	if source != "" {
		src, err := text(source, 256*1024, false)
		if err != nil {
			return nil, err
		}
		fields = append(fields, protobuf.Bytes(6, src))
	}
	item, err := protobuf.Message(fields...)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Uint(1, 1),
		protobuf.Bytes(2, item),
	)
}

// AppMsgForwardRequest builds CGI 222 /cgi-bin/micromsg-bin/sendappmsg for any
// verified app-message subtype matching upstream forward.rs:app_msg_send_request.
func AppMsgForwardRequest(profile *DeviceProfile, uin uint32, ownUsername, destination, contentXML, clientID string, createdAt, subtype uint32, md5Hex string, fileType *uint32, forwardType uint32) ([]byte, error) {
	if createdAt == 0 || subtype == 0 || contentXML == "" || len(contentXML) > maxForwardAppMsgBytes ||
		strings.IndexByte(contentXML, 0) >= 0 {
		return nil, errors.New("invalid_app_msg_send_request")
	}
	own, err := text(ownUsername, 256, false)
	if err != nil {
		return nil, err
	}
	dest, err := text(destination, 256, false)
	if err != nil {
		return nil, err
	}
	cid, err := text(clientID, 1024, false)
	if err != nil {
		return nil, err
	}
	if md5Hex != "" && !validHex32(md5Hex) {
		return nil, errors.New("invalid app msg MD5")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	app, err := protobuf.Message(
		protobuf.Bytes(1, own),
		protobuf.Bytes(2, nil),
		protobuf.Uint(3, 0),
		protobuf.Bytes(4, dest),
		protobuf.Uint(5, uint64(subtype)),
		protobuf.Bytes(6, []byte(contentXML)),
		protobuf.Uint(7, uint64(createdAt)),
		protobuf.Bytes(8, cid),
		protobuf.Int32(10, 1),
		protobuf.Bytes(13, nil),
		protobuf.Bytes(14, nil),
		protobuf.Bytes(15, nil),
	)
	if err != nil {
		return nil, err
	}
	fields := [][]byte{
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, app),
		protobuf.Bytes(5, []byte(strings.ToLower(md5Hex))),
	}
	if fileType != nil {
		fields = append(fields, protobuf.Uint(6, uint64(*fileType)))
	}
	fields = append(fields,
		protobuf.Uint(9, 0),
		protobuf.Uint(10, 0),
		protobuf.Uint(11, uint64(forwardType)),
	)
	return protobuf.Message(fields...)
}

// ContactLabel is one account contact tag/label (CGIs 635–639).
type ContactLabel struct {
	ID   uint32
	Name string
}

// ContactLabelAssignment replaces one contact's label ID set in CGI 638.
type ContactLabelAssignment struct {
	Username string
	LabelIDs []uint32
}

// ValidateContactLabelName enforces the official Contacts Manager label rules
// matching upstream contact_labels.rs:validate_label_name.
func ValidateContactLabelName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("contact_label_name_empty")
	}
	if !utf8.ValidString(name) || len(name) > maxLabelNameBytes {
		return errors.New("contact_label_name_too_long")
	}
	if len(utf16.Encode([]rune(name))) > maxLabelNameUTF16 {
		return errors.New("contact_label_name_too_long")
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '、' || r == '，' || r == '；' || r == ',' || r == ';' {
			return errors.New("contact_label_name_invalid_character")
		}
	}
	return nil
}

// JoinContactLabelIDs formats label IDs as comma-separated decimal values.
func JoinContactLabelIDs(ids []uint32) (string, error) {
	seen := make(map[uint32]bool, len(ids))
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == 0 || id == newContactLabelID {
			return "", errors.New("contact_label_id_invalid")
		}
		if seen[id] {
			return "", errors.New("contact_label_id_repeated")
		}
		seen[id] = true
		parts = append(parts, strconv.FormatUint(uint64(id), 10))
	}
	return strings.Join(parts, ","), nil
}

// ParseContactLabelIDs parses a ModContact field 61 comma-separated label list.
func ParseContactLabelIDs(list string) ([]uint32, error) {
	if len(list) > maxLabelIDListBytes {
		return nil, errors.New("contact_label_list_too_long")
	}
	var out []uint32
	seen := make(map[uint32]bool)
	for _, raw := range strings.Split(list, ",") {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		for i := 0; i < len(tok); i++ {
			if tok[i] < '0' || tok[i] > '9' {
				return nil, errors.New("contact_label_id_invalid")
			}
		}
		v, err := strconv.ParseUint(tok, 10, 32)
		if err != nil || v == 0 {
			return nil, errors.New("contact_label_id_invalid")
		}
		id := uint32(v)
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// ContactLabelIDsFromModContact reads ModContact field 61 label IDs.
func ContactLabelIDsFromModContact(rawModContact []byte) ([]uint32, error) {
	fields, err := protobuf.Decode(rawModContact)
	if err != nil {
		return nil, err
	}
	raw, ok, err := protobuf.OptionalData(fields, 61)
	if err != nil || !ok {
		return nil, err
	}
	if len(raw) > maxLabelIDListBytes || !utf8.Valid(raw) {
		return nil, errors.New("contact_label_list_too_long")
	}
	return ParseContactLabelIDs(string(raw))
}

// ContactLabelListRequest builds CGI 639 /cgi-bin/micromsg-bin/getcontactlabellist.
func ContactLabelListRequest(profile *DeviceProfile, uin uint32) ([]byte, error) {
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(protobuf.Bytes(1, base))
}

// AddContactLabelsRequest builds CGI 635 /cgi-bin/micromsg-bin/addcontactlabel.
func AddContactLabelsRequest(profile *DeviceProfile, uin uint32, names []string) ([]byte, error) {
	if len(names) == 0 || len(names) > maxLabelEntries {
		return nil, errors.New("contact_label_count_invalid")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	parts := [][]byte{
		protobuf.Bytes(1, base),
		protobuf.Uint(2, uint64(len(names))),
	}
	for _, name := range names {
		if err := ValidateContactLabelName(name); err != nil {
			return nil, err
		}
		pair, err := protobuf.Message(
			protobuf.Bytes(1, []byte(name)),
			protobuf.Uint(2, uint64(newContactLabelID)),
		)
		if err != nil {
			return nil, err
		}
		parts = append(parts, protobuf.Bytes(3, pair))
	}
	return protobuf.Message(parts...)
}

// DeleteContactLabelsRequest builds CGI 636 /cgi-bin/micromsg-bin/delcontactlabel.
func DeleteContactLabelsRequest(profile *DeviceProfile, uin uint32, ids []uint32) ([]byte, error) {
	if len(ids) == 0 {
		return nil, errors.New("contact_label_count_invalid")
	}
	joined, err := JoinContactLabelIDs(ids)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, []byte(joined)),
	)
}

// ModifyContactLabelsRequest builds CGI 638 /cgi-bin/micromsg-bin/modifycontactlabellist.
func ModifyContactLabelsRequest(profile *DeviceProfile, uin uint32, assignments []ContactLabelAssignment) ([]byte, error) {
	if len(assignments) == 0 || len(assignments) > maxLabelEntries {
		return nil, errors.New("contact_label_count_invalid")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	parts := [][]byte{
		protobuf.Bytes(1, base),
		protobuf.Uint(2, uint64(len(assignments))),
	}
	seen := make(map[string]bool, len(assignments))
	for _, a := range assignments {
		if a.Username == "" || len(a.Username) > 256 || hasControlOrSpace(a.Username) {
			return nil, errors.New("invalid contact label username")
		}
		if seen[a.Username] {
			return nil, errors.New("contact_label_user_repeated")
		}
		seen[a.Username] = true
		joined, err := JoinContactLabelIDs(a.LabelIDs)
		if err != nil {
			return nil, err
		}
		entry, err := protobuf.Message(
			protobuf.Bytes(1, []byte(a.Username)),
			protobuf.Bytes(2, []byte(joined)),
		)
		if err != nil {
			return nil, err
		}
		parts = append(parts, protobuf.Bytes(3, entry))
	}
	return protobuf.Message(parts...)
}

// DecodeContactLabelList decodes CGI 639 getcontactlabellist and CGI 635 addcontactlabel replies.
func DecodeContactLabelList(input []byte) ([]ContactLabel, error) {
	if len(input) > 16<<20 {
		return nil, errors.New("contact label response exceeds bound")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return nil, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return nil, err
	}
	if err := checkCode("contact", code); err != nil {
		return nil, err
	}
	declared, err := protobuf.Scalar(fields, 2)
	if err != nil {
		return nil, err
	}
	var out []ContactLabel
	seen := make(map[uint32]bool)
	for _, f := range fields {
		if f.Number != 3 {
			continue
		}
		if len(out) >= maxLabelEntries || f.Value.Type != protobuf.BytesValue {
			return nil, errors.New("invalid contact label entry")
		}
		pair, err := protobuf.Decode(f.Value.Bytes)
		if err != nil {
			return nil, err
		}
		nameBytes, _, err := protobuf.OptionalData(pair, 1)
		if err != nil || len(nameBytes) > maxLabelNameBytes || !utf8.Valid(nameBytes) {
			return nil, errors.New("invalid contact label name")
		}
		idRaw, err := protobuf.Scalar(pair, 2)
		if err != nil || idRaw == 0 || idRaw >= newContactLabelID {
			return nil, errors.New("invalid contact label identity")
		}
		id := uint32(idRaw)
		if seen[id] {
			return nil, errors.New("repeated contact label identity")
		}
		seen[id] = true
		out = append(out, ContactLabel{ID: id, Name: string(nameBytes)})
	}
	if uint64(len(out)) != declared {
		return nil, errors.New("contact label count mismatch")
	}
	return out, nil
}

// DecodeContactLabelAck decodes CGIs 636, 637, and 638 replies carrying only BaseResponse.
func DecodeContactLabelAck(input []byte) error {
	if len(input) > 16<<20 {
		return errors.New("contact label response exceeds bound")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return err
	}
	return checkCode("contact", code)
}

func skStringField(fields []protobuf.Field, number uint32) (string, error) {
	raw, ok, err := protobuf.OptionalData(fields, number)
	if err != nil || !ok {
		return "", err
	}
	inner, err := protobuf.Decode(raw)
	if err != nil {
		return "", err
	}
	b, ok, err := protobuf.OptionalData(inner, 1)
	if err != nil || !ok {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", errors.New("invalid utf8")
	}
	return string(b), nil
}

func optStr(fields []protobuf.Field, number uint32) string {
	b, ok, err := protobuf.OptionalData(fields, number)
	if err != nil || !ok || !utf8.Valid(b) {
		return ""
	}
	return string(b)
}

func optU32(fields []protobuf.Field, number uint32) uint32 {
	v, ok, err := protobuf.OptionalScalar(fields, number)
	if err != nil || !ok || v > math.MaxUint32 {
		return 0
	}
	return uint32(v)
}

func cleanCardText(raw string, maxBytes int, allowMultiline bool) string {
	if len(raw) > maxBytes {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			if allowMultiline && (r == '\n' || r == '\r' || r == '\t') {
				continue
			}
			return ""
		}
	}
	return raw
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}
