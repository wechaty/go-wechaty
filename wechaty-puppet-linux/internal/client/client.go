package client

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/business"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// ClientOptions configures the native login client. All fields are optional.
type ClientOptions struct {
	LongHost       string
	ShortHost      string
	Timeout        time.Duration
	ReceiveBudget  int
	Pins           []Pin
	BusinessPins   map[uint32]BusinessPin
	DialContext    func(ctx context.Context, network, address string) (net.Conn, error)
	HTTPClient     *http.Client
	EnableLANLogin bool
}

type preloginFunc func(ctx context.Context, longHost, shortHost string, cgi uint16, path string, plain, cookie, authKey []byte, fixedVersion uint16) ([]byte, []byte, uint16, error)

// LoginClient performs native login and transport operations. Construct it
// with NewLoginClient.
type LoginClient struct {
	opts         ClientOptions
	mmtlsOpts    mmtls.Options
	businessPins map[uint32]BusinessPin
	prelogin     preloginFunc
}

// NewLoginClient validates options. It makes no network request.
func NewLoginClient(opts ClientOptions) (*LoginClient, error) {
	normalized, mmtlsOpts, err := normalizeClientOptions(opts)
	if err != nil {
		return nil, err
	}
	c := &LoginClient{
		opts:         normalized,
		businessPins: normalized.BusinessPins,
		mmtlsOpts:    mmtlsOpts,
	}
	c.prelogin = c.preloginRPC
	return c, nil
}

func normalizeClientOptions(opts ClientOptions) (ClientOptions, mmtls.Options, error) {
	if opts.LongHost == "" {
		opts.LongHost = "long.weixin.qq.com"
	}
	if opts.ShortHost == "" {
		opts.ShortHost = "short.weixin.qq.com"
	}
	if err := validateHost(opts.LongHost); err != nil {
		return ClientOptions{}, mmtls.Options{}, err
	}
	if err := validateHost(opts.ShortHost); err != nil {
		return ClientOptions{}, mmtls.Options{}, err
	}
	if opts.Timeout == 0 {
		opts.Timeout = 30 * time.Second
	}
	if opts.Timeout < 0 || opts.Timeout > 120*time.Second {
		return ClientOptions{}, mmtls.Options{}, errors.New("invalid native timeout")
	}
	if opts.ReceiveBudget != 0 && (opts.ReceiveBudget < 1024 || opts.ReceiveBudget > limits.MaxReceiveBudget) {
		return ClientOptions{}, mmtls.Options{}, errors.New("invalid receive budget")
	}
	var pins []mmtls.Pin
	if opts.Pins != nil {
		pins = make([]mmtls.Pin, len(opts.Pins))
		for i, pin := range opts.Pins {
			pins[i] = mmtls.Pin{Version: pin.Version, ECDSAPEM: pin.ECDSAPEM}
		}
	}
	return opts, mmtls.Options{
		Timeout:       opts.Timeout,
		ReceiveBudget: opts.ReceiveBudget,
		Pins:          pins,
		DialContext:   opts.DialContext,
		HTTPClient:    opts.HTTPClient,
	}, nil
}

func validateHost(host string) error {
	return mmtls.ValidateHost(host)
}

// StartQRLogin requests a QR challenge for device. Display attempt.QRPNG
// privately, poll with PollLogin, then call CompleteLogin on approval.
func (c *LoginClient) StartQRLogin(ctx context.Context, device *DeviceProfile, computerName string) (*LoginAttempt, error) {
	if device == nil {
		return nil, errors.New("nil device profile")
	}
	if err := device.Validate(); err != nil {
		return nil, err
	}
	plain, err := wire.QRRequest(device, computerName)
	if err != nil {
		return nil, err
	}
	reply, cookie, keyVersion, err := c.prelogin(
		ctx,
		c.opts.LongHost,
		c.opts.ShortHost,
		502,
		"/cgi-bin/micromsg-bin/getloginqrcode",
		plain,
		nil,
		nil,
		0,
	)
	if err != nil {
		return nil, translateServiceError(err)
	}
	qr, err := wire.DecodeQR(reply)
	if err != nil {
		return nil, translateServiceError(err)
	}
	now := wire.UnixTime()
	attempt := &LoginAttempt{
		Schema:       1,
		Device:       *device,
		ComputerName: computerName,
		QRPNG:        qr.Image,
		Width:        qr.Width,
		Height:       qr.Height,
		CreatedAt:    now,
		ExpiresAt:    now + 240,
		Identifier:   qr.Identifier,
		NotifyKey:    qr.NotifyKey,
		Cookie:       cookie,
		KeyVersion:   keyVersion,
		LongHost:     c.opts.LongHost,
		ShortHost:    c.opts.ShortHost,
		Status:       LoginPending,
	}
	if err := attempt.validateAt(now); err != nil {
		return nil, err
	}
	return attempt, nil
}

// PollLogin polls an issued challenge. Only an already-issued poll is
// repeatable; QR creation, credential exchange and sends are single-submission.
func (c *LoginClient) PollLogin(ctx context.Context, attempt *LoginAttempt) (LoginStatus, error) {
	if attempt == nil {
		return LoginPending, errors.New("nil login attempt")
	}
	now := wire.UnixTime()
	if attempt.locallyExpired(now) {
		attempt.Status = LoginExpired
		return LoginExpired, nil
	}
	if err := attempt.validateAt(now); err != nil {
		return attempt.Status, err
	}
	if attempt.Status == LoginCompleted || attempt.Status == LoginCancelled || attempt.Status == LoginRejected {
		return attempt.Status, ErrLoginTerminal
	}
	request, err := wire.PollRequest(&attempt.Device, attempt.Identifier)
	if err != nil {
		return attempt.Status, err
	}
	reply, cookie, _, err := c.prelogin(
		ctx,
		attempt.LongHost,
		attempt.ShortHost,
		503,
		"/cgi-bin/micromsg-bin/checkloginqrcode",
		request,
		attempt.Cookie,
		nil,
		attempt.KeyVersion,
	)
	if err != nil {
		return attempt.Status, translateServiceError(err)
	}
	response, err := wire.DecodePoll(reply, attempt.NotifyKey)
	if err != nil {
		return attempt.Status, translateServiceError(err)
	}
	if len(cookie) != 0 {
		if len(cookie) > 15 {
			return attempt.Status, errors.New("invalid login cookie")
		}
		attempt.Cookie = append([]byte(nil), cookie...)
	}
	if response.LANChallenge && response.HasStatus && response.Status <= 2 {
		if !c.opts.EnableLANLogin {
			return attempt.Status, ErrLANChallengeUnsupported
		}
		if err := c.startLANLogin(ctx, attempt); err != nil {
			return attempt.Status, err
		}
		return attempt.Status, nil
	}
	if response.HasStatus {
		switch response.Status {
		case 0:
			if attempt.Status != LoginScanned {
				attempt.Status = LoginPending
			}
		case 1:
			attempt.Status = LoginScanned
		case 2:
			attempt.stopLANLogin()
			attempt.Status = LoginApproved
			attempt.Credential3 = append([]byte(nil), response.Credential3...)
			attempt.Credential4 = append([]byte(nil), response.Credential4...)
		default:
			attempt.stopLANLogin()
			attempt.Status = LoginRejected
		}
	}
	return attempt.Status, nil
}

// CompleteLogin exchanges an approved challenge for account credentials. It
// submits the credential exchange once; a redirect is followed at most once.
func (c *LoginClient) CompleteLogin(ctx context.Context, attempt *LoginAttempt) (*AccountState, error) {
	if err := attempt.Validate(); err != nil {
		return nil, err
	}
	if attempt.Status != LoginApproved {
		return nil, ErrLoginNotApproved
	}
	if len(attempt.Credential3) == 0 || len(attempt.Credential4) == 0 {
		return nil, errors.New("approved login lacks credentials")
	}
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		return nil, err
	}
	defer inner.Zero()
	request, err := wire.ManualAuth(&attempt.Device, attempt.ComputerName, attempt.Credential3, attempt.Credential4, inner.Public(), attempt.KeyInfo)
	if err != nil {
		return nil, err
	}
	longHost := attempt.LongHost
	shortHost := attempt.ShortHost
	cookie := attempt.Cookie
	for redirect := 0; ; redirect++ {
		reply, nextCookie, _, err := c.prelogin(
			ctx,
			longHost,
			shortHost,
			252,
			"/cgi-bin/micromsg-bin/secmanualauth",
			request,
			cookie,
			nil,
			0,
		)
		if err != nil {
			return nil, translateServiceError(err)
		}
		fields, err := protobuf.Decode(reply)
		if err != nil {
			return nil, err
		}
		code, err := protobuf.BaseCode(fields)
		if err != nil {
			return nil, err
		}
		if code == -301 && redirect == 0 {
			longHost, shortHost, err = wire.DecodeRedirect(fields)
			if err != nil {
				return nil, err
			}
			cookie = nextCookie
			continue
		}
		if code != 0 {
			return nil, &ServiceRejected{Service: "account_authentication", Code: code}
		}
		state, err := reduceAuth(reply, nil, inner, &attempt.Device, nextCookie)
		if err != nil {
			return nil, err
		}
		state.LongHost = longHost
		state.ShortHost = shortHost
		if err := state.Validate(); err != nil {
			return nil, err
		}
		attempt.Status = LoginCompleted
		zero(attempt.Credential3)
		zero(attempt.Credential4)
		attempt.Credential3 = nil
		attempt.Credential4 = nil
		return state, nil
	}
}

// StartSavedDeviceLogin requests phone approval for an existing saved device
// without presenting a QR. state must contain a non-empty AutoAuthKey.
func (c *LoginClient) StartSavedDeviceLogin(ctx context.Context, state *AccountState, computerName string) (*LoginAttempt, error) {
	if state == nil {
		return nil, errors.New("nil account state")
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	if len(state.AutoAuthKey) == 0 {
		return nil, errors.New("saved-device login requires an auto-auth key")
	}
	privateKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		return nil, err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		return nil, err
	}
	publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
	request, err := wire.PushLogin(&state.Device, state.OwnUsername, state.AutoAuthKey, publicPEM)
	if err != nil {
		return nil, err
	}
	longHost := state.LongHost
	if longHost == "" {
		longHost = c.opts.LongHost
	}
	shortHost := state.ShortHost
	if shortHost == "" {
		shortHost = c.opts.ShortHost
	}
	reply, cookie, keyVersion, err := c.prelogin(
		ctx,
		longHost,
		shortHost,
		654,
		"/cgi-bin/micromsg-bin/pushloginurl",
		request,
		state.Cookie,
		nil,
		0,
	)
	if err != nil {
		return nil, translateServiceError(err)
	}
	push, err := wire.DecodePush(reply)
	if err != nil {
		return nil, translateServiceError(err)
	}
	if len(cookie) == 0 {
		cookie = state.Cookie
	}
	now := wire.UnixTime()
	device := state.Device
	device.DeviceID = append([]byte(nil), state.Device.DeviceID...)
	attempt := &LoginAttempt{
		Schema:       1,
		Device:       device,
		ComputerName: computerName,
		CreatedAt:    now,
		ExpiresAt:    now + 240,
		Identifier:   push.Identifier,
		NotifyKey:    push.NotifyKey,
		Cookie:       append([]byte(nil), cookie...),
		KeyVersion:   keyVersion,
		LongHost:     longHost,
		ShortHost:    shortHost,
		KeyInfo:      append([]byte(nil), state.KeyInfo...),
		Status:       LoginPending,
	}
	if err := attempt.validateAt(now); err != nil {
		return nil, err
	}
	return attempt, nil
}

// RenewSession performs one AutoAuth exchange with saved credentials. The
// returned state retains the account identity and replaces accepted key
// sections. It does not fall back to QR.
func (c *LoginClient) RenewSession(ctx context.Context, state *AccountState, computerName string) (*AccountState, error) {
	if state == nil {
		return nil, errors.New("nil account state")
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	if len(state.AutoAuthKey) == 0 {
		return nil, errors.New("auto-auth requires a saved token")
	}
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		return nil, err
	}
	defer inner.Zero()
	request, err := wire.AutoAuthRequest(&state.Device, state.UIN, state.AutoAuthKey, state.KeyInfo, computerName, inner.Public())
	if err != nil {
		return nil, err
	}
	longHost := state.LongHost
	if longHost == "" {
		longHost = c.opts.LongHost
	}
	shortHost := state.ShortHost
	if shortHost == "" {
		shortHost = c.opts.ShortHost
	}
	cookie := append([]byte(nil), state.Cookie...)
	for redirect := 0; redirect <= 1; redirect++ {
		reply, nextCookie, _, err := c.prelogin(
			ctx,
			longHost,
			shortHost,
			763,
			"/cgi-bin/micromsg-bin/secautoauth",
			request,
			cookie,
			state.AutoAuthKey,
			0,
		)
		if err != nil {
			return nil, translateServiceError(err)
		}
		fields, err := protobuf.Decode(reply)
		if err != nil {
			return nil, err
		}
		code, err := protobuf.BaseCode(fields)
		if err != nil {
			return nil, err
		}
		if code == -301 && redirect == 0 {
			longHost, shortHost, err = wire.DecodeRedirect(fields)
			if err != nil {
				return nil, err
			}
			cookie = nextCookie
			continue
		}
		if code != 0 {
			return nil, &ServiceRejected{Service: "automatic_authentication", Code: code}
		}
		next, err := reduceAuth(reply, state, inner, &state.Device, nextCookie)
		if err != nil {
			return nil, err
		}
		next.LongHost = longHost
		next.ShortHost = shortHost
		if err := next.Validate(); err != nil {
			return nil, err
		}
		return next, nil
	}
	return nil, errors.New("auto-auth redirect limit reached")
}

func (c *LoginClient) profileForRegion(region uint32) (business.PublicProfile, error) {
	if pin, ok := c.businessPins[region]; ok {
		return business.PublicProfile{
			Version:      pin.Version,
			Point:        append([]byte(nil), pin.Point...),
			SignaturePEM: pin.SignaturePEM,
		}, nil
	}
	return business.ProfileForRegion(region)
}

func (c *LoginClient) preloginRPC(ctx context.Context, longHost, shortHost string, cgi uint16, path string, plain, cookie, authKey []byte, fixedVersion uint16) ([]byte, []byte, uint16, error) {
	session, err := mmtls.Connect(ctx, longHost, c.mmtlsOpts)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = session.Close() }()
	region := session.CertRegion
	if fixedVersion != 0 {
		if fixedVersion == 50005 {
			region = 2
		} else {
			region = 1
		}
	}
	profile, err := c.profileForRegion(region)
	if err != nil {
		return nil, nil, 0, err
	}
	prepared, err := business.Prepare(plain, profile, authKey)
	if err != nil {
		return nil, nil, 0, err
	}
	defer prepared.Zero()
	packet, err := business.PreloginPacket(prepared, cgi, profile.Version, cookie)
	if err != nil {
		return nil, nil, 0, err
	}
	reply, err := mmtls.ShortExchange(ctx, &session.Short, shortHost, path, packet, c.mmtlsOpts)
	if err != nil {
		return nil, nil, 0, err
	}
	envelope, err := business.Split(reply)
	if err != nil {
		return nil, nil, 0, err
	}
	if envelope.ReturnCode != 0 {
		return nil, nil, 0, &ServiceRejected{Service: "native_envelope", Code: envelope.ReturnCode}
	}
	if envelope.CGI != uint64(cgi) || envelope.Encryption != 12 {
		return nil, nil, 0, errors.New("unexpected prelogin response policy")
	}
	plainReply, err := prepared.DecryptReply(envelope.Payload)
	if err != nil {
		return nil, nil, 0, err
	}
	return plainReply, envelope.Cookie, profile.Version, nil
}

func reduceAuth(plain []byte, previous *AccountState, inner *nativecrypto.ECDHKey, device *DeviceProfile, cookie []byte) (*AccountState, error) {
	fields, err := protobuf.Decode(plain)
	if err != nil {
		return nil, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, &ServiceRejected{Service: "account_authentication", Code: code}
	}
	maskValue, err := protobuf.Scalar(fields, 2)
	if err != nil {
		return nil, err
	}
	mask := uint32(maskValue)
	for _, item := range []struct {
		bit    uint32
		number uint32
	}{
		{1, 3},
		{2, 4},
		{4, 5},
	} {
		if mask&item.bit != 0 {
			if _, err := protobuf.Data(fields, item.number); err != nil {
				return nil, err
			}
		}
	}
	var state *AccountState
	if previous != nil {
		state = cloneAccountState(previous)
	} else {
		state = &AccountState{
			Schema:    1,
			Device:    *device,
			LongHost:  "long.weixin.qq.com",
			ShortHost: "short.weixin.qq.com",
		}
	}
	state.AuthSnapshot.UpdateMask = mask
	state.AuthSnapshot.Response = append([]byte(nil), plain...)
	for _, item := range []struct {
		number uint32
		target *[]byte
	}{
		{3, &state.AuthSnapshot.Auth},
		{4, &state.AuthSnapshot.Account},
		{5, &state.AuthSnapshot.Network},
		{6, &state.AuthSnapshot.AXAuth},
	} {
		section, ok, err := protobuf.OptionalData(fields, item.number)
		if err != nil {
			return nil, err
		}
		if ok {
			*item.target = append([]byte(nil), section...)
		}
	}
	if accountRaw, ok, err := protobuf.OptionalData(fields, 4); err != nil {
		return nil, err
	} else if ok {
		account, err := protobuf.Decode(accountRaw)
		if err != nil {
			return nil, err
		}
		if name, ok, err := protobuf.OptionalData(account, 1); err != nil {
			return nil, err
		} else if ok {
			if !utf8.Valid(name) {
				return nil, errors.New("invalid account username")
			}
			username := string(name)
			if previous != nil && previous.OwnUsername != username {
				return nil, errors.New("auth account identity changed")
			}
			state.OwnUsername = username
		}
	}
	if mask&1 != 0 {
		authRaw, err := protobuf.Data(fields, 3)
		if err != nil {
			return nil, err
		}
		auth, err := protobuf.Decode(authRaw)
		if err != nil {
			return nil, err
		}
		uinValue, err := protobuf.Scalar(auth, 1)
		if err != nil {
			return nil, err
		}
		uin := uint32(uinValue)
		if uin == 0 {
			return nil, errors.New("invalid auth UIN")
		}
		if previous != nil && previous.UIN != uin {
			return nil, errors.New("auth UIN changed")
		}
		session, requestKey, responseKey, err := business.AccountKeys(inner, authRaw)
		if err != nil {
			return nil, err
		}
		state.UIN = uin
		state.SessionKey = session
		state.RequestKey = requestKey
		state.ResponseKey = responseKey
		if raw, ok, err := protobuf.OptionalData(auth, 4); err != nil {
			return nil, err
		} else if ok {
			autoAuth, err := protobuf.Unbuffer(raw)
			if err != nil {
				return nil, err
			}
			state.AutoAuthKey = autoAuth
		}
		if raw, ok, err := protobuf.OptionalData(auth, 9); err != nil {
			return nil, err
		} else if ok {
			password, err := protobuf.Unbuffer(raw)
			if err != nil {
				return nil, err
			}
			if len(password) != 0 && len(password) != 32 {
				return nil, errors.New("invalid native database password")
			}
			state.DatabasePassword = password
		}
		if raw, ok, err := protobuf.OptionalData(auth, 10); err != nil {
			return nil, err
		} else if ok {
			keyInfo, err := protobuf.Unbuffer(raw)
			if err != nil {
				return nil, err
			}
			state.KeyInfo = keyInfo
		}
	} else if previous == nil {
		return nil, errors.New("initial auth has no key section")
	}
	if len(cookie) != 0 {
		if len(cookie) > 15 {
			return nil, errors.New("invalid auth cookie")
		}
		state.Cookie = append([]byte(nil), cookie...)
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	return state, nil
}

func translateServiceError(err error) error {
	var rejected *wire.ServiceRejected
	if errors.As(err, &rejected) {
		return &ServiceRejected{Service: rejected.Service, Code: rejected.Code}
	}
	return err
}
