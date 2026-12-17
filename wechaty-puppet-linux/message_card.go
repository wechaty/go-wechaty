package puppetlinux

import (
	"errors"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/state/msgxml"
)

type cardNode = msgxml.Node

const (
	maxCardContentBytes    = msgxml.MaxCardContentBytes
	maxCardNodes           = msgxml.MaxCardNodes
	maxCardDepth           = msgxml.MaxCardDepth
	maxCardTextBytes       = msgxml.MaxCardTextBytes
	maxCardURLBytes        = msgxml.MaxCardURLBytes
	maxContactIDBytes      = msgxml.MaxContactIDBytes
	maxContactContentBytes = msgxml.MaxContactBytes
	maxLocationIdentifier  = msgxml.MaxLocationIdentifier
)

// MessageURL returns one parsed shared-link card from cached profile content.
// Standard link subtypes are supported; other app-message kinds remain
// ErrUnsupported.
func (p *PuppetLinux) MessageURL(id string) (*schemas.UrlLinkPayload, error) {
	message, err := p.messageByID(id)
	if err != nil {
		return nil, err
	}
	return linkCardPayload(message)
}

// MessageLocation returns one parsed static location pin from cached profile
// content. Live-location sharing is not joined.
func (p *PuppetLinux) MessageLocation(id string) (*schemas.LocationPayload, error) {
	message, err := p.messageByID(id)
	if err != nil {
		return nil, err
	}
	return locationCardPayload(message)
}

func (p *PuppetLinux) messageByID(id string) (model.Message, error) {
	if p.store != nil {
		if message, ok := p.store.get(id); ok {
			return message, nil
		}
	}
	if p.profile == nil {
		return model.Message{}, ErrUnsupported
	}
	messageID, err := model.ParseMessageID(id)
	if err != nil {
		return model.Message{}, err
	}
	message, err := p.profile.Message(messageID)
	if err != nil {
		return model.Message{}, mapProfileErr(err)
	}
	return message, nil
}

func linkCardPayload(message model.Message) (*schemas.UrlLinkPayload, error) {
	if message.Type != 49 {
		return nil, ErrUnsupported
	}
	content, ok := messageCardContent(message)
	if !ok {
		return nil, model.ErrInvalidMetadata
	}
	card, err := msgxml.ParseLinkCard(message.LocalType, content)
	if err != nil {
		return nil, mapMsgXMLErr(err)
	}
	return &schemas.UrlLinkPayload{
		Title:        card.Title,
		Description:  card.Description,
		Url:          card.URL,
		ThumbnailUrl: card.ThumbnailURL,
	}, nil
}

func locationCardPayload(message model.Message) (*schemas.LocationPayload, error) {
	if message.Type != 48 {
		return nil, ErrUnsupported
	}
	content, ok := messageCardContent(message)
	if !ok {
		return nil, model.ErrInvalidMetadata
	}
	loc, err := msgxml.ParseLocationCard(content)
	if err != nil {
		return nil, mapMsgXMLErr(err)
	}
	return &schemas.LocationPayload{
		Latitude:  loc.Latitude,
		Longitude: loc.Longitude,
		Name:      loc.Name,
		Address:   loc.Address,
	}, nil
}

func mapMsgXMLErr(err error) error {
	switch {
	case errors.Is(err, msgxml.ErrUnsupported):
		return ErrUnsupported
	case errors.Is(err, msgxml.ErrResourceLimit):
		return model.ErrResourceLimit
	case errors.Is(err, msgxml.ErrInvalidMetadata):
		return model.ErrInvalidMetadata
	default:
		return err
	}
}

func messageCardContent(message model.Message) (string, bool) {
	if message.Content.Text == nil {
		return "", false
	}
	peer, sender := "", ""
	if message.Peer != nil {
		peer = *message.Peer
	}
	if message.Sender != nil {
		sender = *message.Sender
	}
	return msgxml.StripGroupPrefix(*message.Content.Text, peer, sender), true
}

func isChatroom(peer string) bool { return msgxml.IsChatroom(peer) }

func parseXMLTree(content, rootName string, maxBytes, maxNodes int) (*cardNode, error) {
	node, err := msgxml.ParseTree(content, rootName, maxBytes, maxNodes)
	if err != nil {
		return nil, mapMsgXMLErr(err)
	}
	return node, nil
}

func nodeAttribute(node *cardNode, name string) (string, bool) { return msgxml.Attr(node, name) }
func validSharedLinkURL(raw string) bool                       { return msgxml.ValidSharedLinkURL(raw) }
func validThumbnailURL(raw string) bool                        { return msgxml.ValidThumbnailURL(raw) }
