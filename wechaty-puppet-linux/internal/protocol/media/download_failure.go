package media

import (
	"errors"
	"fmt"
)

// DownloadFailureCause identifies a privacy-safe CDN download failure cause.
type DownloadFailureCause string

const (
	CauseReplyEmpty                DownloadFailureCause = "reply_empty"
	CauseReplyUnreadable           DownloadFailureCause = "reply_unreadable"
	CauseReplyTooLarge             DownloadFailureCause = "reply_too_large"
	CauseReplyFieldInvalid         DownloadFailureCause = "reply_field_invalid"
	CauseSequenceMismatch          DownloadFailureCause = "sequence_mismatch"
	CauseRangeStartMismatch        DownloadFailureCause = "range_start_mismatch"
	CauseEmptyPayload              DownloadFailureCause = "empty_payload"
	CauseTotalSizeOutOfRange       DownloadFailureCause = "total_size_out_of_range"
	CauseTotalSizeExpectedMismatch DownloadFailureCause = "total_size_expected_mismatch"
	CauseTotalSizeChanged          DownloadFailureCause = "total_size_changed"
	CauseRangeBoundsInconsistent   DownloadFailureCause = "range_bounds_inconsistent"
	CauseShortStrictChunk          DownloadFailureCause = "short_strict_chunk"
	CauseMissingResponseDigest     DownloadFailureCause = "missing_response_digest"
	CauseVideoResponseSizeInvalid  DownloadFailureCause = "video_response_size_invalid"
	CauseVideoSelectionChanged     DownloadFailureCause = "video_selection_changed"
	CauseResponseDigestChanged     DownloadFailureCause = "response_digest_changed"
	CauseRepresentationChanged     DownloadFailureCause = "representation_field_changed"
	CauseUnsupportedVideoControl   DownloadFailureCause = "unsupported_video_control"
	CausePlaintextLimitExceeded    DownloadFailureCause = "plaintext_limit_exceeded"
	CauseTransferIncomplete        DownloadFailureCause = "transfer_incomplete"
)

// DownloadFailure records privacy-safe structured diagnostics for a CDN
// download failure. No URLs, endpoints, AES keys, digests, or payloads are held.
type DownloadFailure struct {
	Cause        DownloadFailureCause
	Field        string
	Position     uint64
	RequestedEnd *uint64
	ReplyStart   *uint64
	ReplyEnd     *uint64
	ReplyTotal   *uint64
	PayloadBytes *uint64
	Actual       *int64
}

func (f *DownloadFailure) Error() string {
	if f.Field != "" {
		return fmt.Sprintf("media: cdn download failed (%s, field=%s, pos=%d)", f.Cause, f.Field, f.Position)
	}
	return fmt.Sprintf("media: cdn download failed (%s, pos=%d)", f.Cause, f.Position)
}

// DownloadFailureCauseOf extracts the typed DownloadFailureCause if err wraps
// a *DownloadFailure.
func DownloadFailureCauseOf(err error) (DownloadFailureCause, bool) {
	var df *DownloadFailure
	if errors.As(err, &df) {
		return df.Cause, true
	}
	return "", false
}
