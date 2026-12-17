package puppetlinux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

const maxContactAliasBytes = 256

// SetContactAlias writes one personal remark from a fresh native contact
// snapshot. It does not write the read-only profile.
func (p *PuppetLinux) SetContactAlias(contactID, alias string) error {
	if err := validateContactAliasTarget(contactID); err != nil {
		return err
	}
	if err := validateContactAlias(alias); err != nil {
		return err
	}
	session, timeout, err := p.sendSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := session.SetContactAlias(ctx, contactID, alias)
	if err != nil {
		if errors.Is(err, driver.ErrSessionStopped) ||
			errors.Is(err, driver.ErrContactUnavailable) {
			return err
		}
		var rejected *driver.ServiceRejected
		if errors.As(err, &rejected) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrContactMutationUncertain, err)
	}
	if result.Uncertain {
		return ErrContactMutationUncertain
	}
	if !result.Accepted {
		return &driver.ServiceRejected{Service: "oplog", Code: result.ServiceCode}
	}
	p.overlay.recordAlias(contactID, alias)
	p.observed.touchContact(contactID, "")
	_ = p.DirtyPayload(schemas.PayloadTypeContact, contactID)
	return nil
}

func validateContactAliasTarget(value string) error {
	if value == "" || len(value) > maxContactIDBytes ||
		!utf8.ValidString(value) || strings.Contains(value, "@") {
		return errors.New("wechaty-puppet-linux: invalid contact alias target")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("wechaty-puppet-linux: invalid contact alias target")
		}
	}
	return nil
}

func validateContactAlias(value string) error {
	if len(value) > maxContactAliasBytes || !utf8.ValidString(value) ||
		strings.TrimSpace(value) != value {
		return errors.New("wechaty-puppet-linux: invalid contact alias")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("wechaty-puppet-linux: invalid contact alias")
		}
	}
	return nil
}
