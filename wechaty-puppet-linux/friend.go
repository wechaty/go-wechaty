package puppetlinux

import (
	"context"
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

// FriendshipSearchWeixin performs one direct WeChat-ID discovery. The adapter
// retains the private verification ticket for a later FriendshipAdd.
func (p *PuppetLinux) FriendshipSearchWeixin(weixin string) (string, error) {
	session, timeout, err := p.sendSession()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := session.SearchFriend(ctx, weixin)
	if err != nil {
		return "", err
	}
	return result.Username, nil
}

// FriendshipAdd submits one verification request using a ticket from a prior
// FriendshipSearchWeixin. It never retries.
func (p *PuppetLinux) FriendshipAdd(contactID, hello string) error {
	session, timeout, err := p.sendSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err = session.AddFriend(ctx, contactID, hello)
	if err == nil {
		return nil
	}
	if errors.Is(err, driver.ErrSessionStopped) ||
		errors.Is(err, driver.ErrFriendSearchRequired) {
		return err
	}
	var rejected *driver.ServiceRejected
	if errors.As(err, &rejected) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrFriendRequestUncertain, err)
}
