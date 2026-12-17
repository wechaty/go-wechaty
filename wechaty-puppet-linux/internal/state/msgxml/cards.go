package msgxml

import (
	"encoding/xml"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// LinkCard is a parsed Type-49 subtype 3/4/5 shared-link message.
type LinkCard struct {
	Title        string
	Description  string
	URL          string
	ThumbnailURL string
}

// LocationCard is a parsed Type-48 static location message.
type LocationCard struct {
	Latitude  float64
	Longitude float64
	Name      string
	Address   string
}

// RecallNotice is a parsed Type-10002 recall control notice.
type RecallNotice struct {
	Thread   string
	ServerID string
}

// ReferMessage is a parsed Type-49 subtype-57 quote/reply payload.
type ReferMessage struct {
	ReplyTitle  string
	RawType     int64
	SourceMsgID string
	TalkerID    string
	RoomID      string
	DisplayName string
	Content     string
	Timestamp   time.Time
}

// StoredAppSubtype extracts the high 32-bit app subtype encoded in SQLite local_type.
func StoredAppSubtype(localType string) (uint64, bool) {
	value, err := strconv.ParseUint(localType, 10, 64)
	if err != nil {
		return 0, false
	}
	return value >> 32, true
}

// AppSubtype extracts the numeric <appmsg><type> subtype from a Type-49 XML body.
func AppSubtype(localType, content string) int {
	if stored, ok := StoredAppSubtype(localType); ok && stored > 0 && stored <= math.MaxInt32 {
		return int(stored)
	}
	if content == "" {
		return 0
	}
	root, err := ParseMsg(content)
	if err != nil {
		return 0
	}
	app := Child(root, "appmsg")
	if app == nil {
		return 0
	}
	subtype, err := cardSubtype(app)
	if err != nil {
		return 0
	}
	return subtype
}

// AttachmentTitle extracts <appmsg><title> from a Type-49 attachment XML body.
func AttachmentTitle(content string) string {
	if content == "" {
		return ""
	}
	root, err := ParseMsg(content)
	if err != nil {
		return ""
	}
	app := Child(root, "appmsg")
	if app == nil {
		return ""
	}
	return Field(app, "title", MaxCardTextBytes)
}

// ParseLinkCard parses a Type-49 subtype 3/4/5 link card XML body.
func ParseLinkCard(localType, content string) (LinkCard, error) {
	root, err := ParseMsg(content)
	if err != nil {
		return LinkCard{}, err
	}
	app := Child(root, "appmsg")
	if app == nil {
		return LinkCard{}, ErrUnsupported
	}
	subtype, err := cardSubtype(app)
	if err != nil {
		return LinkCard{}, err
	}
	if subtype < 3 || subtype > 5 {
		return LinkCard{}, ErrUnsupported
	}
	stored, ok := StoredAppSubtype(localType)
	if !ok || (stored != 0 && stored != uint64(subtype)) {
		return LinkCard{}, ErrUnsupported
	}
	title := Field(app, "title", MaxCardTextBytes)
	description := Field(app, "des", MaxCardTextBytes)
	rawURL := Field(app, "url", MaxCardURLBytes)
	rawThumbnail := Field(app, "thumburl", MaxCardURLBytes)
	if !ValidSharedLinkURL(rawURL) {
		rawURL = ""
	}
	if !ValidThumbnailURL(rawThumbnail) {
		rawThumbnail = ""
	}
	if title == "" && description == "" && rawURL == "" {
		return LinkCard{}, ErrUnsupported
	}
	return LinkCard{
		Title:        title,
		Description:  description,
		URL:          rawURL,
		ThumbnailURL: rawThumbnail,
	}, nil
}

// ParseLocationCard parses a Type-48 static location pin XML body.
func ParseLocationCard(content string) (LocationCard, error) {
	root, err := ParseMsg(content)
	if err != nil {
		return LocationCard{}, err
	}
	pin := Child(root, "location")
	if pin == nil {
		return LocationCard{}, ErrUnsupported
	}
	if len(pin.Children) != 0 {
		return LocationCard{}, ErrInvalidMetadata
	}
	attrs := make(map[string]string)
	for _, attr := range pin.Attrs {
		if attr.Name.Space == "xmlns" || (attr.Name.Space == "" && attr.Name.Local == "xmlns") {
			continue
		}
		if attr.Name.Space != "" {
			return LocationCard{}, ErrInvalidMetadata
		}
		if _, exists := attrs[attr.Name.Local]; exists {
			return LocationCard{}, ErrInvalidMetadata
		}
		attrs[attr.Name.Local] = attr.Value
	}
	latitude, err := parseCoordinate(attrs["x"], 90)
	if err != nil {
		return LocationCard{}, err
	}
	longitude, err := parseCoordinate(attrs["y"], 180)
	if err != nil {
		return LocationCard{}, err
	}
	name, ok := parseAttributeText(attrs["poiname"], MaxLocationText)
	if !ok {
		return LocationCard{}, ErrInvalidMetadata
	}
	address, ok := parseAttributeText(attrs["label"], MaxLocationText)
	if !ok {
		return LocationCard{}, ErrInvalidMetadata
	}
	if raw, present := attrs["scale"]; present && raw != "" {
		if _, err := strconv.ParseInt(raw, 10, 32); err != nil {
			return LocationCard{}, ErrInvalidMetadata
		}
	}
	if _, ok := parseAttributeText(attrs["maptype"], MaxLocationIdentifier); !ok {
		return LocationCard{}, ErrInvalidMetadata
	}
	if _, ok := parseAttributeText(attrs["poiid"], MaxLocationIdentifier); !ok {
		return LocationCard{}, ErrInvalidMetadata
	}
	return LocationCard{
		Latitude:  latitude,
		Longitude: longitude,
		Name:      name,
		Address:   address,
	}, nil
}

// ParseContactCard parses an attribute-only Type-42 shared contact card XML.
func ParseContactCard(content string) (string, error) {
	if len(content) > MaxContactBytes {
		return "", ErrResourceLimit
	}
	root, err := ParseMsg(content)
	if err != nil {
		return "", err
	}
	if len(root.Children) != 0 || strings.TrimSpace(root.Text.String()) != "" {
		return "", ErrUnsupported
	}
	var username, nickname string
	seen := make(map[string]struct{}, len(root.Attrs))
	for _, attr := range root.Attrs {
		if attr.Name.Space == "xmlns" || (attr.Name.Space == "" && attr.Name.Local == "xmlns") {
			continue
		}
		if attr.Name.Space != "" {
			return "", ErrUnsupported
		}
		if _, exists := seen[attr.Name.Local]; exists {
			return "", ErrUnsupported
		}
		seen[attr.Name.Local] = struct{}{}
		switch attr.Name.Local {
		case "username":
			username = attr.Value
		case "nickname":
			nickname = attr.Value
		}
	}
	if !validContactUsername(username) || !validContactNickname(nickname) {
		return "", ErrUnsupported
	}
	return username, nil
}

// ParseRecallNotice parses a bounded Type-10002 <sysmsg type="revokemsg"> payload.
func ParseRecallNotice(text string) (RecallNotice, bool) {
	if !utf8.ValidString(text) {
		return RecallNotice{}, false
	}
	root, ok := recallControlXML(text)
	if !ok {
		index := strings.Index(text, ":\n")
		if index <= 0 || index > MaxRecallThreadBytes || index+2 >= len(text) {
			return RecallNotice{}, false
		}
		prefix := text[:index]
		if strings.HasSuffix(prefix, "@chatroom") || !ValidMentionID(prefix) {
			return RecallNotice{}, false
		}
		root, ok = recallControlXML(text[index+2:])
		if !ok {
			return RecallNotice{}, false
		}
	}
	if len(root.Children) != 1 {
		return RecallNotice{}, false
	}
	revoke := root.Children[0]
	if revoke.Name.Space != "" || revoke.Name.Local != "revokemsg" {
		return RecallNotice{}, false
	}
	allowed := map[string]bool{
		"session": true, "msgid": true, "newmsgid": true, "replacemsg": true,
		"revoketime": true, "announcement_id": true,
	}
	seen := make(map[string]bool, len(revoke.Children))
	for _, child := range revoke.Children {
		if child.Name.Space != "" || !allowed[child.Name.Local] || seen[child.Name.Local] {
			return RecallNotice{}, false
		}
		seen[child.Name.Local] = true
	}
	thread, ok := LeafRaw(ChildAnySpace(revoke, "session"), MaxRecallThreadBytes)
	if !ok || thread == "" {
		return RecallNotice{}, false
	}
	for _, r := range thread {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return RecallNotice{}, false
		}
	}
	rawServer, ok := LeafRaw(ChildAnySpace(revoke, "newmsgid"), MaxRecallThreadBytes)
	if !ok {
		return RecallNotice{}, false
	}
	server := strings.TrimSpace(rawServer)
	parsed, err := strconv.ParseUint(server, 10, 64)
	if err != nil || parsed == 0 || strconv.FormatUint(parsed, 10) != server {
		return RecallNotice{}, false
	}
	if node := ChildAnySpace(revoke, "replacemsg"); node != nil {
		value, ok := LeafRaw(node, MaxRecallNoticeBytes)
		if !ok {
			return RecallNotice{}, false
		}
		for _, r := range value {
			if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
				return RecallNotice{}, false
			}
		}
	}
	if node := ChildAnySpace(revoke, "announcement_id"); node != nil {
		if len(node.Attrs) != 0 || len(node.Children) != 0 || node.Text.String() != "" ||
			ChildAnySpace(revoke, "revoketime") != nil {
			return RecallNotice{}, false
		}
	}
	return RecallNotice{Thread: thread, ServerID: server}, true
}

// ParseMentionIDs parses <msgsource><atuserlist> into deduplicated, validated IDs.
func ParseMentionIDs(sourceXML string) []string {
	if sourceXML == "" {
		return nil
	}
	root, err := ParseTree(sourceXML, "msgsource", MaxCardContentBytes, MaxCardNodes)
	if err != nil {
		return nil
	}
	raw := Field(root, "atuserlist", MaxCardTextBytes)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" || len(id) > MaxMentionIDBytes || !ValidMentionID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		if len(out) >= MaxMentionIDs {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ParseReferMessage parses an incoming Type-49 subtype-57 quote/reply payload.
func ParseReferMessage(rawXML string) (ReferMessage, bool) {
	trimmed := strings.TrimSpace(rawXML)
	if idx := strings.IndexByte(trimmed, '<'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	if !strings.Contains(trimmed, "<refermsg") {
		return ReferMessage{}, false
	}
	var envelope struct {
		AppMsg struct {
			Title    string `xml:"title"`
			Type     string `xml:"type"`
			ReferMsg struct {
				Type        string `xml:"type"`
				SvrID       string `xml:"svrid"`
				FromUsr     string `xml:"fromusr"`
				ChatUsr     string `xml:"chatusr"`
				DisplayName string `xml:"displayname"`
				Content     string `xml:"content"`
				CreateTime  string `xml:"createtime"`
			} `xml:"refermsg"`
		} `xml:"appmsg"`
	}
	if err := xml.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return ReferMessage{}, false
	}
	if strings.TrimSpace(envelope.AppMsg.Type) != "57" {
		return ReferMessage{}, false
	}
	r := envelope.AppMsg.ReferMsg
	refTypeInt, _ := strconv.ParseInt(strings.TrimSpace(r.Type), 10, 64)
	var ts time.Time
	if ct, err := strconv.ParseInt(strings.TrimSpace(r.CreateTime), 10, 64); err == nil && ct > 0 {
		ts = time.Unix(ct, 0)
	}
	talker := strings.TrimSpace(r.ChatUsr)
	roomID := ""
	from := strings.TrimSpace(r.FromUsr)
	if IsChatroom(from) {
		roomID = from
	} else if talker == "" {
		talker = from
	}
	return ReferMessage{
		ReplyTitle:  envelope.AppMsg.Title,
		RawType:     refTypeInt,
		SourceMsgID: strings.TrimSpace(r.SvrID),
		TalkerID:    talker,
		RoomID:      roomID,
		DisplayName: r.DisplayName,
		Content:     r.Content,
		Timestamp:   ts,
	}, true
}

func recallControlXML(text string) (*Node, bool) {
	if len(text) > MaxRecallXMLBytes+RecallGroupPrefixSize {
		return nil, false
	}
	root, err := ParseTree(text, "sysmsg", MaxRecallXMLBytes, MaxRecallNodes)
	if err != nil {
		return nil, false
	}
	value, ok := Attr(root, "type")
	if !ok || value != "revokemsg" {
		return nil, false
	}
	for _, child := range root.Children {
		if child.Name.Space != "" || child.Name.Local != "revokemsg" {
			return nil, false
		}
	}
	return root, true
}

func cardSubtype(app *Node) (int, error) {
	raw := Field(app, "type", 20)
	if raw == "" {
		return 0, nil
	}
	subtype, err := strconv.Atoi(raw)
	if err != nil || subtype <= 0 {
		return 0, ErrInvalidMetadata
	}
	return subtype, nil
}

func parseCoordinate(raw string, limit float64) (float64, error) {
	if raw == "" {
		return 0, ErrInvalidMetadata
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < -limit || value > limit {
		return 0, ErrInvalidMetadata
	}
	return value, nil
}

func parseAttributeText(raw string, max int) (string, bool) {
	value := strings.TrimSpace(raw)
	if len(value) > max {
		return "", false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return value, true
}

func validContactUsername(value string) bool {
	if value == "" || len(value) > MaxContactIDBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func validContactNickname(value string) bool {
	if len(value) > MaxContactNickBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
