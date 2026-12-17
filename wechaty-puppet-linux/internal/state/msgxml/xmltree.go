// Package msgxml provides bounded, XXE-safe XML parsers and validators for
// WeChat message payloads (link cards, static locations, shared contact cards,
// quote/refer messages, recall control notices, and @-mention sources).
package msgxml

import (
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxCardContentBytes   = 256 << 10
	MaxCardNodes          = 4096
	MaxCardDepth          = 32
	MaxCardTextBytes      = 16384
	MaxCardURLBytes       = 8192
	MaxLocationText       = 4096
	MaxLocationIdentifier = 1024
	MaxContactBytes       = 128 << 10
	MaxContactIDBytes     = 256
	MaxContactNickBytes   = 4096
	MaxRecallXMLBytes     = 128 << 10
	MaxRecallNodes        = 256
	MaxRecallThreadBytes  = 512
	MaxRecallNoticeBytes  = 16 << 10
	RecallGroupPrefixSize = 514
	MaxMentionIDs         = 100
	MaxMentionIDBytes     = 512
)

var (
	ErrInvalidMetadata = errors.New("msgxml: invalid metadata")
	ErrResourceLimit   = errors.New("msgxml: resource limit exceeded")
	ErrUnsupported     = errors.New("msgxml: unsupported message form")
)

// Node is one element in a bounded parsed XML tree.
type Node struct {
	Name     xml.Name
	Attrs    []xml.Attr
	Text     strings.Builder
	Children []*Node
}

// IsChatroom reports whether peer is a WeChat chatroom or enterprise group ID.
func IsChatroom(peer string) bool {
	return strings.HasSuffix(peer, "@chatroom") || strings.HasSuffix(peer, "@im.chatroom")
}

// StripGroupPrefix removes a leading "<sender>:\n" envelope from a group message.
func StripGroupPrefix(content, peer, sender string) string {
	if peer != "" && sender != "" && IsChatroom(peer) {
		return strings.TrimPrefix(content, sender+":\n")
	}
	return content
}

// ParseMsg parses a bounded <msg> XML document.
func ParseMsg(content string) (*Node, error) {
	return ParseTree(content, "msg", MaxCardContentBytes, MaxCardNodes)
}

// ParseTree parses a bounded XML document whose root element must match
// rootName with no namespace. DOCTYPE and ENTITY declarations are rejected.
func ParseTree(content, rootName string, maxBytes, maxNodes int) (*Node, error) {
	if len(content) > maxBytes {
		return nil, ErrResourceLimit
	}
	upper := strings.ToUpper(content)
	if strings.Contains(upper, "<!DOCTYPE") || strings.Contains(upper, "<!ENTITY") {
		return nil, ErrInvalidMetadata
	}
	decoder := xml.NewDecoder(strings.NewReader(content))
	var root *Node
	var stack []*Node
	nodes := 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrInvalidMetadata
		}
		switch value := token.(type) {
		case xml.StartElement:
			nodes++
			if nodes > maxNodes {
				return nil, ErrResourceLimit
			}
			if len(stack) >= MaxCardDepth {
				return nil, ErrInvalidMetadata
			}
			node := &Node{Name: value.Name, Attrs: append([]xml.Attr(nil), value.Attr...)}
			if len(stack) == 0 {
				if root != nil {
					return nil, ErrInvalidMetadata
				}
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, ErrInvalidMetadata
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if strings.TrimSpace(string(value)) != "" {
					return nil, ErrInvalidMetadata
				}
				continue
			}
			_, _ = stack[len(stack)-1].Text.Write(value)
		case xml.Directive:
			return nil, ErrInvalidMetadata
		case xml.Comment, xml.ProcInst:
		}
	}
	if root == nil || len(stack) != 0 || root.Name.Local != rootName || root.Name.Space != "" {
		return nil, ErrInvalidMetadata
	}
	return root, nil
}

// Attr returns the unique un-namespaced attribute value on node.
func Attr(node *Node, name string) (string, bool) {
	value := ""
	found := false
	for _, attr := range node.Attrs {
		if attr.Name.Space != "" || attr.Name.Local != name {
			continue
		}
		if found {
			return "", false
		}
		value = attr.Value
		found = true
	}
	return value, found
}

// Child returns the unique un-namespaced child element with local name.
func Child(node *Node, name string) *Node {
	var found *Node
	for _, child := range node.Children {
		if child.Name.Local != name {
			continue
		}
		if found != nil {
			return nil
		}
		found = child
	}
	if found == nil || found.Name.Space != "" {
		return nil
	}
	return found
}

// ChildAnySpace returns the unique child matching name regardless of namespace.
func ChildAnySpace(node *Node, name string) *Node {
	var found *Node
	for _, child := range node.Children {
		if child.Name.Local != name {
			continue
		}
		if found != nil {
			return nil
		}
		found = child
	}
	return found
}

// Leaf validates and returns trimmed text from a leaf element.
func Leaf(node *Node, max int) (string, bool) {
	if node == nil || len(node.Children) != 0 {
		return "", false
	}
	value := strings.TrimSpace(node.Text.String())
	if value == "" || len(value) > max {
		return "", false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "", false
		}
	}
	return value, true
}

// Field returns trimmed leaf text of node's unique child named name.
func Field(node *Node, name string, max int) string {
	value, _ := Leaf(Child(node, name), max)
	return value
}

// LeafRaw validates UTF-8 and length on an untrimmed leaf element.
func LeafRaw(node *Node, max int) (string, bool) {
	if node == nil || len(node.Children) != 0 {
		return "", false
	}
	value := node.Text.String()
	if len(value) > max || !utf8.ValidString(value) {
		return "", false
	}
	return value, true
}

// ValidMentionID validates a single WeChat username token in mention lists.
func ValidMentionID(id string) bool {
	if id == "" || len(id) > MaxMentionIDBytes || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == ',' || r == '<' || r == '>' || r == '&' {
			return false
		}
	}
	return true
}

// ParseSharedLinkURL validates an HTTP(S) shared-link URL without userinfo.
func ParseSharedLinkURL(raw string) (*url.URL, bool) {
	if raw == "" || len(raw) > MaxCardURLBytes {
		return nil, false
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return nil, false
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" {
		return nil, false
	}
	if parsed.User != nil {
		if parsed.User.Username() != "" {
			return nil, false
		}
		if _, present := parsed.User.Password(); present {
			return nil, false
		}
	}
	return parsed, true
}

// ValidSharedLinkURL reports whether raw is a safe shared-link URL.
func ValidSharedLinkURL(raw string) bool {
	_, ok := ParseSharedLinkURL(raw)
	return ok
}

// ValidThumbnailURL reports whether raw is a safe public thumbnail URL.
func ValidThumbnailURL(raw string) bool {
	parsed, ok := ParseSharedLinkURL(raw)
	if !ok || parsed.Fragment != "" {
		return false
	}
	if port := parsed.Port(); port != "" {
		defaultPort := (parsed.Scheme == "http" && port == "80") ||
			(parsed.Scheme == "https" && port == "443")
		if !defaultPort {
			return false
		}
	}
	host := parsed.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if strings.Contains(host, ":") {
			if !publicIPv6(ip) {
				return false
			}
		} else if !publicIPv4(ip) {
			return false
		}
	}
	return true
}

func publicIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	a, b, c := v4[0], v4[1], v4[2]
	nonPublic := a == 0 ||
		a == 10 ||
		a == 127 ||
		a >= 224 ||
		(a == 100 && b >= 64 && b <= 127) ||
		(a == 169 && b == 254) ||
		(a == 172 && b >= 16 && b <= 31) ||
		(a == 192 && (b == 0 || b == 168 || (b == 2 && c == 0) || (b == 88 && c == 99))) ||
		(a == 198 && (b == 18 || b == 19 || (b == 51 && c == 100))) ||
		(a == 203 && b == 0 && c == 113)
	return !nonPublic
}

func publicIPv6(ip net.IP) bool {
	if len(ip) != net.IPv6len {
		return false
	}
	first := binary.BigEndian.Uint16(ip[0:2])
	second := binary.BigEndian.Uint16(ip[2:4])
	nonPublic := first&0xe000 != 0x2000 ||
		(first == 0x2001 && (second < 0x0200 || second == 0x0db8)) ||
		first == 0x2002 ||
		(first == 0x3fff && second&0xf000 == 0)
	return !nonPublic
}
