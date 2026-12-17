package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	maxAvatarDownloadBytes = 8 << 20
	avatarDownloadTimeout  = 20 * time.Second
)

// InitContactPage is one decoded CGI 851 initcontact pagination reply.
type InitContactPage = wire.InitContactPage

// ContactRecord is one decoded ModContact record.
type ContactRecord = wire.ContactRecord

// RoomMember is one decoded CGI 551 chatroom member.
type RoomMember = wire.RoomMember

// RoomRoster is one decoded CGI 551 chatroom roster.
type RoomRoster = wire.RoomRoster

// GroupDetail is one decoded CGI 223 chatroom info detail.
type GroupDetail = wire.GroupDetail

// AvatarBytes is one decoded CGI 123 avatar reply item.
type AvatarBytes = wire.AvatarBytes

// DecodeModContact parses one NewSync command 2 or 17 ModContact payload.
func DecodeModContact(payload []byte) (ContactRecord, error) {
	return wire.DecodeContactRecord(payload)
}

// DecodeDelContact parses one NewSync command 4 DelContact payload.
func DecodeDelContact(payload []byte) (string, error) {
	return wire.DecodeDeletedContact(payload)
}

// InitContacts fetches one page of contact and chatroom usernames via CGI 851.
func (c *AccountClient) InitContacts(ctx context.Context, contactSeq, roomSeq uint32) (InitContactPage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return InitContactPage{}, ErrAccountStopped
	}
	request, err := wire.InitContactsRequest(c.state.OwnUsername, contactSeq, roomSeq)
	if err != nil {
		return InitContactPage{}, err
	}
	reply, err := c.rpc(ctx, 851, "/cgi-bin/micromsg-bin/initcontact", request)
	if err != nil {
		return InitContactPage{}, translateAccountError(err)
	}
	page, err := wire.DecodeInitContacts(reply)
	if err != nil {
		return InitContactPage{}, translateAccountError(err)
	}
	if page.More && page.ContactSequence == contactSeq && page.RoomSequence == roomSeq {
		return InitContactPage{}, errors.New("contact bootstrap made no cursor progress")
	}
	return page, nil
}

// LookupContacts fetches full ModContact snapshots via CGI 182 in batches of 2.
func (c *AccountClient) LookupContacts(ctx context.Context, usernames []string) ([]ContactRecord, error) {
	if len(usernames) == 0 {
		return nil, nil
	}
	unique := make([]string, 0, len(usernames))
	seen := make(map[string]struct{}, len(usernames))
	for _, u := range usernames {
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		unique = append(unique, u)
	}
	if len(unique) == 0 {
		return nil, nil
	}
	var out []ContactRecord
	for start := 0; start < len(unique); start += 2 {
		end := start + 2
		if end > len(unique) {
			end = len(unique)
		}
		batch := unique[start:end]
		records, err := c.lookupContactsBatch(ctx, batch)
		if err != nil {
			return nil, err
		}
		out = append(out, records...)
	}
	return out, nil
}

func (c *AccountClient) lookupContactsBatch(ctx context.Context, batch []string) ([]ContactRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil, ErrAccountStopped
	}
	request, err := wire.ContactsLookupRequest(&c.state.Device, c.state.UIN, batch)
	if err != nil {
		return nil, err
	}
	reply, err := c.rpc(ctx, 182, "/cgi-bin/micromsg-bin/getcontact", request)
	if err != nil {
		return nil, translateAccountError(err)
	}
	lookup, err := wire.DecodeContactsLookup(reply, batch)
	if err != nil {
		return nil, translateAccountError(err)
	}
	return lookup.Contacts, nil
}

// LookupRoom fetches a chatroom's member roster via CGI 551.
func (c *AccountClient) LookupRoom(ctx context.Context, roomID string, version uint32) (RoomRoster, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return RoomRoster{}, ErrAccountStopped
	}
	request, err := wire.RoomRosterRequest(&c.state.Device, c.state.UIN, roomID, version)
	if err != nil {
		return RoomRoster{}, err
	}
	reply, err := c.rpc(ctx, 551, "/cgi-bin/micromsg-bin/getchatroommemberdetail", request)
	if err != nil {
		return RoomRoster{}, translateAccountError(err)
	}
	roster, err := wire.DecodeRoomRoster(reply, roomID)
	if err != nil {
		return RoomRoster{}, translateAccountError(err)
	}
	return roster, nil
}

// GroupDetail fetches a chatroom's announcement and detail via CGI 223.
func (c *AccountClient) GroupDetail(ctx context.Context, roomID string) (GroupDetail, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return GroupDetail{}, ErrAccountStopped
	}
	request, err := wire.GroupDetailRequest(&c.state.Device, c.state.UIN, roomID)
	if err != nil {
		return GroupDetail{}, err
	}
	reply, err := c.rpc(ctx, 223, "/cgi-bin/micromsg-bin/getchatroominfodetail", request)
	if err != nil {
		return GroupDetail{}, translateAccountError(err)
	}
	detail, err := wire.DecodeGroupDetail(reply, roomID)
	if err != nil {
		return GroupDetail{}, translateAccountError(err)
	}
	return detail, nil
}

// FetchAvatars fetches raw head-image bytes via CGI 123 batchgetheadimg.
func (c *AccountClient) FetchAvatars(ctx context.Context, usernames []string) ([]AvatarBytes, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil, ErrAccountStopped
	}
	request, err := wire.AvatarBatchRequest(&c.state.Device, c.state.UIN, usernames)
	if err != nil {
		return nil, err
	}
	reply, err := c.rpc(ctx, 123, "/cgi-bin/micromsg-bin/batchgetheadimg", request)
	if err != nil {
		return nil, translateAccountError(err)
	}
	avatars, err := wire.DecodeAvatars(reply, usernames)
	if err != nil {
		return nil, translateAccountError(err)
	}
	return avatars, nil
}

// FetchAvatar downloads one validated avatar image, preferring an advertised
// allowlisted avatar URL and falling back to CGI 123 batchgetheadimg.
func (c *AccountClient) FetchAvatar(ctx context.Context, username, avatarURL string) ([]byte, string, error) {
	if avatarURL != "" {
		if data, mediaType, err := DownloadAvatarURL(ctx, avatarURL); err == nil {
			return data, mediaType, nil
		}
	}
	avatars, err := c.FetchAvatars(ctx, []string{username})
	if err != nil {
		return nil, "", err
	}
	for _, item := range avatars {
		if item.Username == username {
			mediaType, err := validateAvatarImage(item.Bytes)
			if err != nil {
				return nil, "", err
			}
			return item.Bytes, mediaType, nil
		}
	}
	return nil, "", errors.New("avatar not available")
}

// AvatarHTTPDoer performs one HTTP request for avatar downloads.
type AvatarHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// DownloadAvatarURL downloads one JPEG/PNG avatar from an allowlisted WeChat
// avatar host without proxies, redirects, or private-IP connections.
func DownloadAvatarURL(ctx context.Context, rawURL string) ([]byte, string, error) {
	client := newPublicAvatarHTTPClient(avatarDownloadTimeout)
	return DownloadAvatarURLWithDoer(ctx, rawURL, client)
}

// DownloadAvatarURLWithDoer downloads and validates one avatar using doer.
func DownloadAvatarURLWithDoer(ctx context.Context, rawURL string, doer AvatarHTTPDoer) ([]byte, string, error) {
	parsed, err := wire.ValidateAvatarURL(rawURL)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := doer.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("avatar fetch failed: status %d", resp.StatusCode)
	}
	for _, enc := range resp.Header.Values("Content-Encoding") {
		if !strings.EqualFold(strings.TrimSpace(enc), "identity") {
			return nil, "", errors.New("avatar content encoding refused")
		}
	}
	var declaredLen int64 = -1
	if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 {
			return nil, "", errors.New("invalid avatar content length")
		}
		if n > maxAvatarDownloadBytes {
			return nil, "", errors.New("avatar size limit exceeded")
		}
		declaredLen = n
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAvatarDownloadBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > maxAvatarDownloadBytes {
		return nil, "", errors.New("avatar size limit exceeded")
	}
	if declaredLen >= 0 && int64(len(body)) != declaredLen {
		return nil, "", errors.New("avatar body truncated")
	}
	mediaType, err := validateAvatarImage(body)
	if err != nil {
		return nil, "", err
	}
	return body, mediaType, nil
}

func validateAvatarImage(raw []byte) (string, error) {
	if len(raw) == 0 || len(raw) > maxAvatarDownloadBytes {
		return "", errors.New("avatar size limit exceeded")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 ||
		uint64(cfg.Width)*uint64(cfg.Height) > 16_777_216 {
		return "", errors.New("avatar format unsupported")
	}
	var mediaType string
	switch format {
	case "jpeg":
		mediaType = "image/jpeg"
	case "png":
		mediaType = "image/png"
	default:
		return "", errors.New("avatar format unsupported")
	}
	if _, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
		return "", errors.New("avatar decode failed")
	}
	return mediaType, nil
}

func newPublicAvatarHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, errors.New("avatar DNS lookup failed")
		}
		for _, ip := range ips {
			if !isPublicIP(ip.IP) {
				return nil, errors.New("avatar DNS resolved non-public address")
			}
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 0 || (v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127) ||
			(v4[0] == 192 && v4[1] == 0) ||
			(v4[0] == 198 && (v4[1] == 18 || v4[1] == 19 || (v4[1] == 51 && v4[2] == 100))) ||
			(v4[0] == 203 && v4[1] == 0 && v4[2] == 113) || v4[0] >= 224 {
			return false
		}
	}
	return true
}
