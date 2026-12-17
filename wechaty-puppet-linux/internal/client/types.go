// Package native is the public Go SDK for the native WeChat client.
//
// It covers the MMTLS transport, QR and saved-device login, authenticated
// account requests (text send, NewSync and native logout) and account state
// derivation. Account state is secret: keep it in memory or an authenticated
// vault, never in logs, files or version control.
package client

import (
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// DeviceProfile is the native device identity used for login.
type DeviceProfile = wire.DeviceProfile

// NewDeviceProfile generates a device ID and validates the profile.
func NewDeviceProfile(deviceType string) (*DeviceProfile, error) {
	return wire.NewDeviceProfile(deviceType)
}

// Pin is a public MMTLS server certificate pin.
type Pin struct {
	Version  uint32
	ECDSAPEM string
}

// BusinessPin is a public business certificate profile.
type BusinessPin struct {
	Region       uint32
	Version      uint16
	Point        []byte
	SignaturePEM string
}

// LoginStatus is the state of a QR login attempt.
type LoginStatus uint8

const (
	// LoginPending means the QR challenge has not been scanned.
	LoginPending LoginStatus = iota
	// LoginScanned means the challenge was scanned and awaits approval.
	LoginScanned
	// LoginApproved means the phone approved the challenge; credentials are ready.
	LoginApproved
	// LoginExpired means the attempt passed its local deadline.
	LoginExpired
	// LoginCancelled means the caller cancelled the attempt.
	LoginCancelled
	// LoginRejected means the server returned a terminal rejection.
	LoginRejected
	// LoginCompleted means CompleteLogin consumed the approval.
	LoginCompleted
)

// String returns a stable status name.
func (s LoginStatus) String() string {
	switch s {
	case LoginPending:
		return "pending"
	case LoginScanned:
		return "scanned"
	case LoginApproved:
		return "approved"
	case LoginExpired:
		return "expired"
	case LoginCancelled:
		return "cancelled"
	case LoginRejected:
		return "rejected"
	case LoginCompleted:
		return "completed"
	default:
		return fmt.Sprintf("LoginStatus(%d)", uint8(s))
	}
}

var (
	// ErrLANChallengeUnsupported reports the experimental native LAN risk
	// challenge, which this milestone does not implement.
	ErrLANChallengeUnsupported = errors.New("native LAN login challenge is not supported")
	// ErrLoginExpired reports that a login attempt passed its local deadline.
	ErrLoginExpired = errors.New("login attempt expired")
	// ErrLoginTerminal reports an attempt that can no longer be polled.
	ErrLoginTerminal = errors.New("login attempt is terminal")
	// ErrLoginNotApproved reports CompleteLogin before phone approval.
	ErrLoginNotApproved = errors.New("login has not been approved")
	// ErrInvalidQuery reports an invalid account request.
	ErrInvalidQuery = errors.New("invalid native query")
	// ErrAccountStopped reports an account request after logout or close.
	ErrAccountStopped = errors.New("native account is stopped")
)

// ServiceRejected is a verified non-zero native service code.
type ServiceRejected struct {
	Service string
	Code    int32
}

// Error implements error and never includes credentials.
func (e *ServiceRejected) Error() string {
	return fmt.Sprintf("native service %s rejected with code %d", e.Service, e.Code)
}

// LoginAttempt is one QR login challenge. Treat its fields as secret.
type LoginAttempt struct {
	Schema             uint32
	Device             DeviceProfile
	ComputerName       string
	QRPNG              []byte
	Width              uint32
	Height             uint32
	CreatedAt          uint32
	ExpiresAt          uint32
	Identifier         []byte
	NotifyKey          []byte
	Cookie             []byte
	KeyVersion         uint16
	LongHost           string
	ShortHost          string
	KeyInfo            []byte
	Credential3        []byte
	Credential4        []byte
	Status             LoginStatus
	lanUploadAttempted bool
	lanChallenge       *lanChallenge
}

// LANLoginState reports the active LAN risk-challenge state ("waiting_for_phone",
// "token_sent", "stopped"), or "" when no LAN challenge has started.
func (a *LoginAttempt) LANLoginState() string {
	if a == nil || a.lanChallenge == nil {
		return ""
	}
	return a.lanChallenge.status()
}

func (a *LoginAttempt) stopLANLogin() {
	if a == nil || a.lanChallenge == nil {
		return
	}
	a.lanChallenge.stop()
	a.lanChallenge = nil
}

// String returns a redacted representation.
func (a *LoginAttempt) String() string {
	if a == nil {
		return "LoginAttempt(nil)"
	}
	return fmt.Sprintf("LoginAttempt{status:%s, created:%d, expires:%d}", a.Status, a.CreatedAt, a.ExpiresAt)
}

func (a *LoginAttempt) locallyExpired(now uint32) bool {
	hard := a.CreatedAt + 900
	deadline := hard
	if len(a.QRPNG) != 0 && a.Status != LoginScanned && a.Status != LoginApproved {
		if a.ExpiresAt < hard {
			deadline = a.ExpiresAt
		}
	}
	return now >= deadline
}

func (a *LoginAttempt) validateAt(now uint32) error {
	if a == nil || a.Schema != 1 || a.locallyExpired(now) {
		return ErrLoginExpired
	}
	if err := a.Device.Validate(); err != nil {
		return err
	}
	if len(a.Identifier) == 0 || len(a.Identifier) > 4096 ||
		len(a.NotifyKey) == 0 || len(a.NotifyKey) > 1024 ||
		len(a.Cookie) > 15 || len(a.KeyInfo) > 1024*1024 {
		return errors.New("invalid login attempt")
	}
	if err := validateHost(a.LongHost); err != nil {
		return err
	}
	if err := validateHost(a.ShortHost); err != nil {
		return err
	}
	if a.KeyVersion != 10014 && a.KeyVersion != 50005 {
		return errors.New("unsupported login key version")
	}
	return nil
}

// Validate checks the attempt at the current time.
func (a *LoginAttempt) Validate() error {
	return a.validateAt(wire.UnixTime())
}

// Zero overwrites the attempt's secret bytes and stops any LAN challenge listener.
func (a *LoginAttempt) Zero() {
	if a == nil {
		return
	}
	a.stopLANLogin()
	zero(a.Identifier)
	zero(a.NotifyKey)
	zero(a.Cookie)
	zero(a.KeyInfo)
	zero(a.Credential3)
	zero(a.Credential4)
}

// AuthSnapshot retains the raw accepted authentication sections. Treat it as
// secret.
type AuthSnapshot struct {
	UpdateMask uint32
	Response   []byte
	Auth       []byte
	Account    []byte
	Network    []byte
	AXAuth     []byte
}

// AccountState is accepted native account credentials. It is secret.
type AccountState struct {
	Schema           uint32
	Device           DeviceProfile
	UIN              uint32
	OwnUsername      string
	Cookie           []byte
	SessionKey       []byte
	RequestKey       []byte
	ResponseKey      []byte
	AutoAuthKey      []byte
	KeyInfo          []byte
	DatabasePassword []byte
	AuthSnapshot     AuthSnapshot
	LongHost         string
	ShortHost        string
}

// String returns a redacted representation.
func (s *AccountState) String() string {
	if s == nil {
		return "AccountState(nil)"
	}
	return fmt.Sprintf("AccountState{schema:%d, uin_set:%t, username_set:%t}", s.Schema, s.UIN != 0, s.OwnUsername != "")
}

// Validate checks credential bounds.
func (s *AccountState) Validate() error {
	if s == nil || s.Schema != 1 || s.UIN == 0 || s.OwnUsername == "" || len(s.OwnUsername) > 256 || containsNUL(s.OwnUsername) {
		return errors.New("invalid native account identity")
	}
	if err := s.Device.Validate(); err != nil {
		return err
	}
	if err := validateHost(s.LongHost); err != nil {
		return err
	}
	if err := validateHost(s.ShortHost); err != nil {
		return err
	}
	if len(s.Cookie) > 15 || len(s.SessionKey) != 16 ||
		(len(s.RequestKey) == 0) != (len(s.ResponseKey) == 0) ||
		(len(s.RequestKey) != 0 && (len(s.RequestKey) != 24 || len(s.ResponseKey) != 24)) ||
		len(s.AutoAuthKey) > 1024*1024 || len(s.KeyInfo) > 1024*1024 ||
		(len(s.DatabasePassword) != 0 && len(s.DatabasePassword) != 32) {
		return errors.New("invalid native account keys")
	}
	for _, section := range [][]byte{
		s.AuthSnapshot.Response,
		s.AuthSnapshot.Auth,
		s.AuthSnapshot.Account,
		s.AuthSnapshot.Network,
		s.AuthSnapshot.AXAuth,
	} {
		if len(section) > 1024*1024 {
			return errors.New("invalid native account snapshot")
		}
	}
	return nil
}

// Zero overwrites the account's secret bytes.
func (s *AccountState) Zero() {
	if s == nil {
		return
	}
	zero(s.Cookie)
	zero(s.SessionKey)
	zero(s.RequestKey)
	zero(s.ResponseKey)
	zero(s.AutoAuthKey)
	zero(s.KeyInfo)
	zero(s.DatabasePassword)
	zero(s.AuthSnapshot.Response)
	zero(s.AuthSnapshot.Auth)
	zero(s.AuthSnapshot.Account)
	zero(s.AuthSnapshot.Network)
	zero(s.AuthSnapshot.AXAuth)
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}
