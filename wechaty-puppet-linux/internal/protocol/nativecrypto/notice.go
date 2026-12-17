package nativecrypto

import "encoding/hex"

// NoticeID returns the native notice checksum for b. The Rust implementation
// computes the MD5 digest, encodes it as lowercase hex, then applies a fixed
// arithmetic transform.
func NoticeID(b []byte) (uint32, error) {
	return fromMD5Hex(hex.EncodeToString(MD5(b)))
}
