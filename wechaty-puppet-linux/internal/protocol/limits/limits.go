// Package limits holds protocol-wide bounds shared by the native client.
package limits

const (
	// MaxMessageBytes is the largest accepted native message, matching
	// wechat-protocol::MAX_MESSAGE_BYTES.
	MaxMessageBytes = 16 << 20
	// MaxRecordPlaintext is the largest plaintext that fits in one MMTLS record.
	MaxRecordPlaintext = 65535 - 16
	// MaxReceiveBudget bounds the bytes accepted by one transport session.
	MaxReceiveBudget = MaxMessageBytes
)
