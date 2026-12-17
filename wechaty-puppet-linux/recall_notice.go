package puppetlinux

import (
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

const maxRecallXMLBytes = msgxml.MaxRecallXMLBytes

type recallNotice = msgxml.RecallNotice

func parseRecallNotice(text string) (recallNotice, bool) {
	return msgxml.ParseRecallNotice(text)
}

// recallControlTarget maps a recall sysmsg to the original Wechaty message ID
// when it is still in the local cache or profile. Otherwise it retains the
// native target server ID for diagnostics.
func (p *PuppetLinux) recallControlTarget(text, peer string) (string, string) {
	notice, ok := msgxml.ParseRecallNotice(text)
	if !ok || (peer != "" && peer != notice.Thread) {
		return text, peer
	}
	if id, found := p.messageIDByServer(notice.Thread, notice.ServerID); found {
		return id, notice.Thread
	}
	return notice.ServerID, notice.Thread
}

func (p *PuppetLinux) messageIDByServer(peer, serverID string) (string, bool) {
	if p.store != nil {
		if message, ok := p.store.findByServer(peer, serverID); ok {
			return message.ID.String(), true
		}
	}
	if p.profile == nil {
		return "", false
	}
	messages, err := p.profile.Messages(model.MessageQuery{Chat: peer, Limit: 1000})
	if err != nil {
		return "", false
	}
	for _, message := range messages {
		if message.ServerID == nil || *message.ServerID != serverID {
			continue
		}
		if message.Peer != nil && *message.Peer != peer {
			continue
		}
		return message.ID.String(), true
	}
	return "", false
}
