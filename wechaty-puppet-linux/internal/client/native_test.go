package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

func pngBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		for y := 0; y < height; y++ {
			img.Set(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func message(t *testing.T, parts ...[]byte) []byte {
	t.Helper()
	out, err := protobuf.Message(parts...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func baseResponse(code int32) []byte {
	value := uint64(uint32(code))
	base, _ := protobuf.Message(protobuf.Uint(1, value))
	return base
}

func qrResponse(t *testing.T) []byte {
	t.Helper()
	return message(t,
		protobuf.Bytes(1, baseResponse(0)),
		protobuf.Bytes(2, protobuf.Buffer(pngBytes(t, 21, 21))),
		protobuf.Bytes(3, []byte("synthetic identifier")),
		protobuf.Uint(4, 7),
		protobuf.Bytes(5, protobuf.Buffer(bytes.Repeat([]byte{0x24}, 16))),
	)
}

func pollResponse(t *testing.T, notifyKey []byte, status uint64, credential3, credential4 []byte, risk bool) []byte {
	t.Helper()
	parts := [][]byte{protobuf.Uint(2, status)}
	if credential3 != nil {
		parts = append(parts, protobuf.Bytes(3, credential3))
	}
	if credential4 != nil {
		parts = append(parts, protobuf.Bytes(4, credential4))
	}
	if risk {
		parts = append(parts, protobuf.Bytes(17, protobuf.Buffer(message(t, protobuf.Uint(1, 11)))))
	}
	notify := message(t, parts...)
	ciphertext, err := nativecrypto.CBCEncrypt(notify, notifyKey)
	if err != nil {
		t.Fatal(err)
	}
	pkg := message(t,
		protobuf.Bytes(1, protobuf.Buffer(ciphertext)),
		protobuf.Uint(2, 0),
	)
	return message(t,
		protobuf.Bytes(1, baseResponse(0)),
		protobuf.Bytes(3, pkg),
	)
}

func TestStartQRLogin(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var sawRequest bool
	client.prelogin = func(_ context.Context, longHost, shortHost string, cgi uint16, path string, plain, cookie, authKey []byte, fixedVersion uint16) ([]byte, []byte, uint16, error) {
		sawRequest = true
		if longHost != "long.weixin.qq.com" || shortHost != "short.weixin.qq.com" {
			t.Fatalf("hosts = %s/%s", longHost, shortHost)
		}
		if cgi != 502 || path != "/cgi-bin/micromsg-bin/getloginqrcode" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		if len(cookie) != 0 || len(authKey) != 0 || fixedVersion != 0 {
			t.Fatalf("cookie/auth/version = %x/%x/%d", cookie, authKey, fixedVersion)
		}
		fields, err := protobuf.Decode(plain)
		if err != nil {
			t.Fatal(err)
		}
		if name, _ := protobuf.Data(fields, 4); string(name) != "synthetic computer" {
			t.Fatalf("computer name = %q", name)
		}
		return qrResponse(t), []byte{1, 2, 3}, 10014, nil
	}
	device, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := client.StartQRLogin(context.Background(), device, "synthetic computer")
	if err != nil {
		t.Fatal(err)
	}
	if !sawRequest {
		t.Fatal("prelogin not called")
	}
	if attempt.Status != LoginPending || len(attempt.QRPNG) == 0 || attempt.Width != 21 || attempt.Height != 21 {
		t.Fatalf("attempt = %+v", attempt)
	}
	if !bytes.Equal(attempt.Cookie, []byte{1, 2, 3}) || attempt.KeyVersion != 10014 {
		t.Fatalf("attempt credentials = %+v", attempt)
	}
	if attempt.LongHost != "long.weixin.qq.com" || attempt.ShortHost != "short.weixin.qq.com" {
		t.Fatalf("hosts = %s/%s", attempt.LongHost, attempt.ShortHost)
	}
	if err := attempt.Validate(); err != nil {
		t.Fatal(err)
	}
}

func newAttempt(t *testing.T) *LoginAttempt {
	t.Helper()
	device, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	now := wire.UnixTime()
	return &LoginAttempt{
		Schema:       1,
		Device:       *device,
		ComputerName: "synthetic computer",
		QRPNG:        []byte{1},
		CreatedAt:    now,
		ExpiresAt:    now + 240,
		Identifier:   []byte("synthetic identifier"),
		NotifyKey:    bytes.Repeat([]byte{0x24}, 16),
		Cookie:       []byte{1},
		KeyVersion:   10014,
		LongHost:     "long.weixin.qq.com",
		ShortHost:    "short.weixin.qq.com",
		Status:       LoginPending,
	}
}

func TestPollLoginStatuses(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	responses := []struct {
		status  uint64
		creds   bool
		want    LoginStatus
		checkFn func(*LoginAttempt)
	}{
		{0, false, LoginPending, nil},
		{1, false, LoginScanned, nil},
		{0, false, LoginScanned, nil},
		{2, true, LoginApproved, func(a *LoginAttempt) {
			if !bytes.Equal(a.Credential3, []byte("cred-3")) || !bytes.Equal(a.Credential4, []byte("cred-4")) {
				t.Fatalf("credentials = %q/%q", a.Credential3, a.Credential4)
			}
		}},
		{3, false, LoginRejected, nil},
	}
	for i, response := range responses {
		client.prelogin = func(_ context.Context, _, _ string, cgi uint16, path string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
			if cgi != 503 || path != "/cgi-bin/micromsg-bin/checkloginqrcode" {
				t.Fatalf("route = %d %s", cgi, path)
			}
			var c3, c4 []byte
			if response.creds {
				c3, c4 = []byte("cred-3"), []byte("cred-4")
			}
			return pollResponse(t, attempt.NotifyKey, response.status, c3, c4, false), []byte{byte(i + 1)}, 10014, nil
		}
		got, err := client.PollLogin(context.Background(), attempt)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got != response.want {
			t.Fatalf("step %d: status = %s, want %s", i, got, response.want)
		}
		if response.checkFn != nil {
			response.checkFn(attempt)
		}
		if attempt.Cookie[0] != byte(i+1) {
			t.Fatalf("step %d: cookie = %x", i, attempt.Cookie)
		}
	}
	if _, err := client.PollLogin(context.Background(), attempt); !errors.Is(err, ErrLoginTerminal) {
		t.Fatalf("terminal error = %v", err)
	}
}

func TestPollLoginLANChallenge(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return pollResponse(t, attempt.NotifyKey, 2, nil, nil, true), nil, 10014, nil
	}
	if _, err := client.PollLogin(context.Background(), attempt); !errors.Is(err, ErrLANChallengeUnsupported) {
		t.Fatalf("error = %v", err)
	}
}

func TestPollLoginExpiry(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	attempt.CreatedAt = wire.UnixTime() - 901
	attempt.ExpiresAt = attempt.CreatedAt + 240
	called := false
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		called = true
		return nil, nil, 0, errors.New("unexpected")
	}
	status, err := client.PollLogin(context.Background(), attempt)
	if err != nil {
		t.Fatal(err)
	}
	if status != LoginExpired || called {
		t.Fatalf("status = %s, called = %t", status, called)
	}
}

func TestPollLoginServiceRejected(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return message(t, protobuf.Bytes(1, baseResponse(9))), nil, 10014, nil
	}
	_, err = client.PollLogin(context.Background(), attempt)
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 9 {
		t.Fatalf("error = %v", err)
	}
}

func decodeInnerPoint(t *testing.T, plain []byte) []byte {
	t.Helper()
	fields, err := protobuf.Decode(plain)
	if err != nil {
		t.Fatal(err)
	}
	rsaRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		t.Fatal(err)
	}
	rsa, err := protobuf.Decode(rsaRaw)
	if err != nil {
		t.Fatal(err)
	}
	ecdhRaw, err := protobuf.Data(rsa, 2)
	if err != nil {
		t.Fatal(err)
	}
	ecdh, err := protobuf.Decode(ecdhRaw)
	if err != nil {
		t.Fatal(err)
	}
	pointRaw, err := protobuf.Data(ecdh, 2)
	if err != nil {
		t.Fatal(err)
	}
	point, err := protobuf.Unbuffer(pointRaw)
	if err != nil {
		t.Fatal(err)
	}
	return point
}

func authResponse(t *testing.T, innerPoint []byte) (response []byte, sessionKey, requestKey, responseKey []byte) {
	t.Helper()
	peer, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	shared, err := peer.Derive(innerPoint)
	if err != nil {
		t.Fatal(err)
	}
	sessionKey = bytes.Repeat([]byte{0x11}, 16)
	encrypted, err := nativecrypto.CBCEncrypt(sessionKey, nativecrypto.MD5(shared))
	if err != nil {
		t.Fatal(err)
	}
	autoAuth := bytes.Repeat([]byte{0x22}, 64)
	password := bytes.Repeat([]byte{0x33}, 32)
	keyInfo := bytes.Repeat([]byte{0x44}, 32)
	requestKey = bytes.Repeat([]byte{0x55}, 24)
	responseKey = bytes.Repeat([]byte{0x66}, 24)
	auth := message(t,
		protobuf.Uint(1, 12345),
		protobuf.Bytes(2, message(t, protobuf.Int32(1, 713), protobuf.Bytes(2, protobuf.Buffer(peer.Public())))),
		protobuf.Bytes(3, protobuf.Buffer(encrypted)),
		protobuf.Uint(19, 4),
		protobuf.Bytes(4, protobuf.Buffer(autoAuth)),
		protobuf.Bytes(9, protobuf.Buffer(password)),
		protobuf.Bytes(10, protobuf.Buffer(keyInfo)),
		protobuf.Bytes(23, protobuf.Buffer(requestKey)),
		protobuf.Bytes(24, protobuf.Buffer(responseKey)),
	)
	account := message(t, protobuf.Bytes(1, []byte("wxid_synthetic")))
	response = message(t,
		protobuf.Bytes(1, baseResponse(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, auth),
		protobuf.Bytes(4, account),
	)
	return response, sessionKey, requestKey, responseKey
}

func TestCompleteLogin(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	attempt.Status = LoginApproved
	attempt.Credential3 = []byte("cred-3")
	attempt.Credential4 = []byte("cred-4")
	var wantSession, wantRequest, wantResponse []byte
	client.prelogin = func(_ context.Context, longHost, shortHost string, cgi uint16, path string, plain, cookie, authKey []byte, fixedVersion uint16) ([]byte, []byte, uint16, error) {
		if cgi != 252 || path != "/cgi-bin/micromsg-bin/secmanualauth" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		if longHost != attempt.LongHost || shortHost != attempt.ShortHost {
			t.Fatalf("hosts = %s/%s", longHost, shortHost)
		}
		if !bytes.Equal(cookie, attempt.Cookie) || len(authKey) != 0 || fixedVersion != 0 {
			t.Fatalf("cookie/auth/version = %x/%x/%d", cookie, authKey, fixedVersion)
		}
		innerPoint := decodeInnerPoint(t, plain)
		var response []byte
		response, wantSession, wantRequest, wantResponse = authResponse(t, innerPoint)
		return response, []byte{9, 9}, 10014, nil
	}
	state, err := client.CompleteLogin(context.Background(), attempt)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Status != LoginCompleted {
		t.Fatalf("status = %s", attempt.Status)
	}
	if len(attempt.Credential3) != 0 || len(attempt.Credential4) != 0 {
		t.Fatal("credentials not zeroed")
	}
	if state.UIN != 12345 || state.OwnUsername != "wxid_synthetic" {
		t.Fatalf("identity = %d/%q", state.UIN, state.OwnUsername)
	}
	if !bytes.Equal(state.SessionKey, wantSession) || !bytes.Equal(state.RequestKey, wantRequest) || !bytes.Equal(state.ResponseKey, wantResponse) {
		t.Fatal("session keys mismatch")
	}
	if len(state.AutoAuthKey) != 64 || len(state.DatabasePassword) != 32 || len(state.KeyInfo) != 32 {
		t.Fatalf("account sections = %d/%d/%d", len(state.AutoAuthKey), len(state.DatabasePassword), len(state.KeyInfo))
	}
	if !bytes.Equal(state.Cookie, []byte{9, 9}) {
		t.Fatalf("cookie = %x", state.Cookie)
	}
	if state.LongHost != attempt.LongHost || state.ShortHost != attempt.ShortHost {
		t.Fatalf("hosts = %s/%s", state.LongHost, state.ShortHost)
	}
	if err := state.Validate(); err != nil {
		t.Fatal(err)
	}
	rendered := fmt.Sprintf("%v", state)
	if strings.Contains(rendered, "wxid_synthetic") || strings.Contains(rendered, string(state.SessionKey)) {
		t.Fatalf("secret leaked: %s", rendered)
	}
}

func TestCompleteLoginRequiresApproval(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	if _, err := client.CompleteLogin(context.Background(), attempt); !errors.Is(err, ErrLoginNotApproved) {
		t.Fatalf("error = %v", err)
	}
}

func TestCompleteLoginRedirectsOnce(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	attempt.Status = LoginApproved
	attempt.Credential3 = []byte("cred-3")
	attempt.Credential4 = []byte("cred-4")
	calls := 0
	client.prelogin = func(_ context.Context, longHost, shortHost string, _ uint16, _ string, plain, cookie, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		calls++
		if calls == 1 {
			if longHost != "long.weixin.qq.com" || shortHost != "short.weixin.qq.com" {
				t.Fatalf("first hosts = %s/%s", longHost, shortHost)
			}
			entry := func(source, target string) []byte {
				return message(t, protobuf.Bytes(1, []byte(source)), protobuf.Bytes(2, []byte(target)))
			}
			hosts := message(t,
				protobuf.Bytes(2, entry("long.weixin.qq.com", "long2.weixin.qq.com")),
				protobuf.Bytes(2, entry("short.weixin.qq.com", "short2.weixin.qq.com")),
			)
			network := message(t, protobuf.Bytes(1, hosts))
			return message(t, protobuf.Bytes(1, baseResponse(-301)), protobuf.Bytes(5, network)), []byte{7}, 10014, nil
		}
		if longHost != "long2.weixin.qq.com" || shortHost != "short2.weixin.qq.com" {
			t.Fatalf("second hosts = %s/%s", longHost, shortHost)
		}
		if !bytes.Equal(cookie, []byte{7}) {
			t.Fatalf("redirect cookie = %x", cookie)
		}
		innerPoint := decodeInnerPoint(t, plain)
		response, _, _, _ := authResponse(t, innerPoint)
		return response, []byte{8}, 10014, nil
	}
	state, err := client.CompleteLogin(context.Background(), attempt)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
	if state.LongHost != "long2.weixin.qq.com" || state.ShortHost != "short2.weixin.qq.com" {
		t.Fatalf("state hosts = %s/%s", state.LongHost, state.ShortHost)
	}
	if !bytes.Equal(state.Cookie, []byte{8}) {
		t.Fatalf("state cookie = %x", state.Cookie)
	}
}

func TestAccountStateValidation(t *testing.T) {
	device, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	valid := &AccountState{
		Schema:      1,
		Device:      *device,
		UIN:         1,
		OwnUsername: "wxid_synthetic",
		SessionKey:  bytes.Repeat([]byte{1}, 16),
		LongHost:    "long.weixin.qq.com",
		ShortHost:   "short.weixin.qq.com",
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := *valid
	bad.SessionKey = []byte{1}
	if err := bad.Validate(); err == nil {
		t.Fatal("short session key accepted")
	}
	bad = *valid
	bad.RequestKey = bytes.Repeat([]byte{1}, 24)
	if err := bad.Validate(); err == nil {
		t.Fatal("unpaired request key accepted")
	}
	bad = *valid
	bad.DatabasePassword = []byte{1}
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid password width accepted")
	}
}

func TestOptionsValidation(t *testing.T) {
	for _, opts := range []ClientOptions{
		{LongHost: "evil.test"},
		{ShortHost: "evil.test"},
		{Timeout: -time.Second},
		{Timeout: 121 * time.Second},
	} {
		if _, err := NewLoginClient(opts); err == nil {
			t.Fatalf("options accepted: %+v", opts)
		}
	}
	if _, err := NewLoginClient(ClientOptions{LongHost: "long.wechat.com", ShortHost: "short.wechat.com", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
}

func TestStartQRLoginErrors(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.StartQRLogin(context.Background(), nil, "computer"); err == nil {
		t.Fatal("nil device accepted")
	}
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return message(t, protobuf.Bytes(1, baseResponse(7))), nil, 10014, nil
	}
	device, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.StartQRLogin(context.Background(), device, "computer")
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 {
		t.Fatalf("error = %v", err)
	}
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return message(t,
			protobuf.Bytes(1, baseResponse(0)),
			protobuf.Bytes(2, protobuf.Buffer([]byte("not a png"))),
			protobuf.Bytes(3, []byte("identifier")),
			protobuf.Uint(4, 1),
			protobuf.Bytes(5, protobuf.Buffer(make([]byte, 16))),
		), nil, 10014, nil
	}
	if _, err := client.StartQRLogin(context.Background(), device, "computer"); err == nil {
		t.Fatal("bad QR accepted")
	}
}

func TestPollLoginNoStatusAndInvalidCookie(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := newAttempt(t)
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return message(t, protobuf.Bytes(1, baseResponse(0))), nil, 10014, nil
	}
	status, err := client.PollLogin(context.Background(), attempt)
	if err != nil || status != LoginPending {
		t.Fatalf("status = %s, err = %v", status, err)
	}
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return pollResponse(t, attempt.NotifyKey, 0, nil, nil, false), make([]byte, 16), 10014, nil
	}
	if _, err := client.PollLogin(context.Background(), attempt); err == nil {
		t.Fatal("oversized cookie accepted")
	}
	bad := newAttempt(t)
	bad.Schema = 2
	if _, err := client.PollLogin(context.Background(), bad); err == nil {
		t.Fatal("invalid attempt accepted")
	}
}

func TestCompleteLoginServiceRejectedAndMissingCredentials(t *testing.T) {
	client, err := NewLoginClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	approved := newAttempt(t)
	approved.Status = LoginApproved
	approved.Credential3 = []byte("cred-3")
	approved.Credential4 = []byte("cred-4")
	client.prelogin = func(_ context.Context, _, _ string, _ uint16, _ string, _, _ []byte, _ []byte, _ uint16) ([]byte, []byte, uint16, error) {
		return message(t, protobuf.Bytes(1, baseResponse(5))), nil, 10014, nil
	}
	_, err = client.CompleteLogin(context.Background(), approved)
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 5 {
		t.Fatalf("error = %v", err)
	}
	missing := newAttempt(t)
	missing.Status = LoginApproved
	if _, err := client.CompleteLogin(context.Background(), missing); err == nil {
		t.Fatal("missing credentials accepted")
	}
}

func TestZeroAndRedaction(t *testing.T) {
	state := &AccountState{
		Schema:           1,
		UIN:              1,
		OwnUsername:      "wxid_secret_name",
		Cookie:           []byte{1},
		SessionKey:       bytes.Repeat([]byte{2}, 16),
		RequestKey:       bytes.Repeat([]byte{3}, 24),
		ResponseKey:      bytes.Repeat([]byte{4}, 24),
		AutoAuthKey:      []byte{5},
		KeyInfo:          []byte{6},
		DatabasePassword: bytes.Repeat([]byte{7}, 32),
		AuthSnapshot: AuthSnapshot{
			Response: []byte{8},
			Auth:     []byte{9},
			Account:  []byte{10},
			Network:  []byte{11},
			AXAuth:   []byte{12},
		},
	}
	if rendered := state.String(); strings.Contains(rendered, "wxid_secret_name") || strings.Contains(rendered, "secret") {
		t.Fatalf("state redaction = %s", rendered)
	}
	state.Zero()
	for name, section := range map[string][]byte{
		"cookie":   state.Cookie,
		"session":  state.SessionKey,
		"request":  state.RequestKey,
		"response": state.ResponseKey,
		"autoauth": state.AutoAuthKey,
		"keyinfo":  state.KeyInfo,
		"password": state.DatabasePassword,
	} {
		for _, b := range section {
			if b != 0 {
				t.Fatalf("%s not zeroed", name)
			}
		}
	}
	attempt := &LoginAttempt{
		Schema:      1,
		Identifier:  []byte("secret identifier"),
		NotifyKey:   []byte("secret notify key"),
		Cookie:      []byte("secret cookie"),
		KeyInfo:     []byte("secret key info"),
		Credential3: []byte("secret credential three"),
		Credential4: []byte("secret credential four"),
	}
	if rendered := attempt.String(); strings.Contains(rendered, "secret") {
		t.Fatalf("attempt redaction = %s", rendered)
	}
	attempt.Zero()
	for name, section := range map[string][]byte{
		"identifier":  attempt.Identifier,
		"notify key":  attempt.NotifyKey,
		"cookie":      attempt.Cookie,
		"key info":    attempt.KeyInfo,
		"credential3": attempt.Credential3,
		"credential4": attempt.Credential4,
	} {
		for _, b := range section {
			if b != 0 {
				t.Fatalf("%s not zeroed", name)
			}
		}
	}
	if got := (&ServiceRejected{Service: "synthetic", Code: 42}).Error(); !strings.Contains(got, "synthetic") || !strings.Contains(got, "42") {
		t.Fatalf("service error = %s", got)
	}
	for _, status := range []LoginStatus{LoginPending, LoginScanned, LoginApproved, LoginExpired, LoginCancelled, LoginRejected, LoginCompleted} {
		if status.String() == "" {
			t.Fatalf("status %d has no name", status)
		}
	}
	if LoginStatus(99).String() == "" {
		t.Fatal("unknown status has no name")
	}
}

func TestProfileForRegionCustomPin(t *testing.T) {
	point := make([]byte, 65)
	point[0] = 4
	client, err := NewLoginClient(ClientOptions{BusinessPins: map[uint32]BusinessPin{
		1: {Region: 1, Version: 10014, Point: point, SignaturePEM: "synthetic pem"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := client.profileForRegion(1)
	if err != nil {
		t.Fatal(err)
	}
	if profile.Version != 10014 || !bytes.Equal(profile.Point, point) || profile.SignaturePEM != "synthetic pem" {
		t.Fatalf("profile = %+v", profile)
	}
	defaultProfile, err := client.profileForRegion(2)
	if err != nil {
		t.Fatal(err)
	}
	if defaultProfile.Version != 50005 || len(defaultProfile.Point) != 65 {
		t.Fatalf("default profile = %+v", defaultProfile)
	}
	if _, err := client.profileForRegion(3); err == nil {
		t.Fatal("region 3 accepted")
	}
}
