package puppetlinux

import (
	"errors"
	"strings"
)

var (
	// ErrUnsupported reports a Wechaty operation whose native capability is not
	// supported by this puppet.
	ErrUnsupported = errors.New("wechaty-puppet-linux: capability not supported")

	// ErrNotFound reports a requested record that is not cached locally.
	ErrNotFound = errors.New("wechaty-puppet-linux: record not found")

	// ErrSendUncertain reports a send whose receipt could not be correlated.
	// Do not retry blindly; inspect the conversation first.
	ErrSendUncertain = errors.New("wechaty-puppet-linux: send outcome is uncertain")

	// ErrInvalidMention reports a malformed Wechaty mention list.
	ErrInvalidMention = errors.New("wechaty-puppet-linux: invalid mention list")

	// ErrInvalidShare reports a malformed shared-link payload or destination.
	ErrInvalidShare = errors.New("wechaty-puppet-linux: invalid share payload")

	// ErrInvalidRecall reports a message that is not an exact, self-authored
	// message with the native source fields required for recall.
	ErrInvalidRecall = errors.New("wechaty-puppet-linux: message cannot be recalled")

	// ErrRecallUncertain reports a recall whose submission outcome could not be
	// established. Do not retry blindly.
	ErrRecallUncertain = errors.New("wechaty-puppet-linux: recall outcome is uncertain")

	// ErrRoomMutationUncertain reports a group create/add/remove whose submission
	// outcome could not be established. Do not retry blindly.
	ErrRoomMutationUncertain = errors.New("wechaty-puppet-linux: room mutation outcome is uncertain")

	// ErrFriendRequestUncertain reports a verification request whose submission
	// outcome could not be established. Do not retry blindly.
	ErrFriendRequestUncertain = errors.New("wechaty-puppet-linux: friend request outcome is uncertain")

	// ErrFriendRequestMissing reports an accept attempt without a cached incoming
	// verification ticket for that contact.
	ErrFriendRequestMissing = errors.New("wechaty-puppet-linux: friend request is missing or expired")

	// ErrContactMutationUncertain reports a contact write whose submission outcome
	// could not be established. Do not retry blindly.
	ErrContactMutationUncertain = errors.New("wechaty-puppet-linux: contact mutation outcome is uncertain")

	// ErrMediaUpload reports a file upload that failed before submission. The
	// message was not sent and retrying is safe.
	ErrMediaUpload = errors.New("wechaty-puppet-linux: media upload failed")

	// ErrInvalidFile reports a missing, unreadable or malformed outgoing file.
	ErrInvalidFile = errors.New("wechaty-puppet-linux: invalid file payload")
)

type multiError []error

func (m multiError) Error() string {
	parts := make([]string, len(m))
	for i, err := range m {
		parts[i] = err.Error()
	}
	return strings.Join(parts, "\n")
}

func (m multiError) Unwrap() []error {
	return []error(m)
}

func joinErrors(errs []error) error {
	var nonNil []error
	for _, err := range errs {
		if err != nil {
			nonNil = append(nonNil, err)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	default:
		return multiError(nonNil)
	}
}
