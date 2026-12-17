package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

const maxRecallPeerBytes = 512

// MessageRecall submits one exact recall for a self-authored message that was
// sent in this session (with a verified server receipt) or is present in the
// profile. It returns false without an error for a verified service rejection.
// Unverified synthetic sync/outbox messages are rejected.
func (p *PuppetLinux) MessageRecall(id string) (bool, error) {
	if request, ok := p.outboxRecall.get(id); ok {
		session, timeout, err := p.sendSession()
		if err != nil {
			return false, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		result, err := session.Recall(ctx, request)
		if err != nil {
			if errors.Is(err, driver.ErrSessionStopped) {
				return false, err
			}
			var rejected *driver.ServiceRejected
			if errors.As(err, &rejected) {
				return false, err
			}
			return false, fmt.Errorf("%w: %v", ErrRecallUncertain, err)
		}
		if result.Accepted {
			p.outboxRecall.remove(id)
		}
		return result.Accepted, nil
	}
	message, err := p.messageByID(id)
	if err != nil {
		return false, err
	}
	request, err := recallRequestForMessage(message)
	if err != nil {
		return false, err
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return false, err
	}
	sender := session.OwnUsername()
	if message.Outgoing == nil || !*message.Outgoing ||
		message.Sender == nil || *message.Sender != sender {
		return false, ErrInvalidRecall
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := session.Recall(ctx, request)
	if err != nil {
		if errors.Is(err, driver.ErrSessionStopped) {
			return false, err
		}
		var rejected *driver.ServiceRejected
		if errors.As(err, &rejected) {
			return false, err
		}
		return false, fmt.Errorf("%w: %v", ErrRecallUncertain, err)
	}
	return result.Accepted, nil
}

func recallRequestForMessage(message model.Message) (driver.RecallRequest, error) {
	if message.Type <= 0 || message.Type >= 10000 {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	if message.ID.Database == "sync" || message.ID.Database == "outbox" {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	if message.Peer == nil || !validRecallPeer(*message.Peer) {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	if message.ServerID == nil || !validRecallServerID(*message.ServerID) {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	localID, err := strconv.ParseUint(message.ID.LocalID, 10, 32)
	if err != nil || localID == 0 {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	if message.CreateTime <= 0 || message.CreateTime > math.MaxUint32 {
		return driver.RecallRequest{}, ErrInvalidRecall
	}
	return driver.RecallRequest{
		PeerUsername:    *message.Peer,
		ServerMessageID: *message.ServerID,
		LocalID:         uint32(localID),
		CreateTime:      uint32(message.CreateTime),
	}, nil
}

func validRecallPeer(value string) bool {
	if value == "" || len(value) > maxRecallPeerBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func validRecallServerID(value string) bool {
	parsed, err := strconv.ParseUint(value, 10, 64)
	return err == nil && parsed != 0 && strconv.FormatUint(parsed, 10) == value
}
