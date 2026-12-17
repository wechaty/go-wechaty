package puppetlinux

import (
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

// MessageContact returns the shared contact's username from a contact card.
func (p *PuppetLinux) MessageContact(id string) (string, error) {
	message, err := p.messageByID(id)
	if err != nil {
		return "", err
	}
	return contactCardID(message)
}

func contactCardID(message model.Message) (string, error) {
	if message.Type != 42 {
		return "", ErrUnsupported
	}
	content, ok := messageCardContent(message)
	if !ok {
		return "", model.ErrInvalidMetadata
	}
	username, err := msgxml.ParseContactCard(content)
	if err != nil {
		return "", mapMsgXMLErr(err)
	}
	return username, nil
}
