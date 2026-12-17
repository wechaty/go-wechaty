package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

func TestPackUnpackCDN(t *testing.T) {
	fields := CdnFields{"b": []byte("2"), "a": []byte("1")}
	packed, err := PackCDN(fields)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := UnpackCDN(packed)
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded["a"]) != "1" || string(decoded["b"]) != "2" {
		t.Fatalf("decoded = %+v", decoded)
	}
	if _, err := PackCDN(CdnFields{"bad key": nil}); err == nil {
		t.Fatal("invalid key accepted")
	}
	if _, err := PackCDN(CdnFields{"a": make([]byte, MaxCDNBody+1)}); err == nil {
		t.Fatal("oversized field accepted")
	}
	if _, err := UnpackCDN(packed[:len(packed)-1]); err == nil {
		t.Fatal("truncated reply accepted")
	}
	if _, err := UnpackCDN([]byte{0, 0, 0, 1, 'a', 0, 0, 0, 0, 0, 0, 0, 1, 'a', 0, 0, 0, 0}); err == nil {
		t.Fatal("duplicate key accepted")
	}
}

func TestMediaCrypto(t *testing.T) {
	key := []byte("0123456789abcdef")
	ciphertext, err := EncryptECB([]byte("plaintext"), key)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := DecryptECB(ciphertext, key)
	if err != nil || string(plaintext) != "plaintext" {
		t.Fatalf("roundtrip = %q, %v", plaintext, err)
	}
	if _, err := DecryptECB(ciphertext, []byte("fedcba9876543210")); err == nil {
		t.Fatal("wrong key accepted")
	}
	if _, err := EncryptECB([]byte("x"), []byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestEncryptRecipient(t *testing.T) {
	encoded, err := EncryptRecipient("alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "@cdn2_") {
		t.Fatalf("recipient = %q", encoded)
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(encoded, "@cdn2_"))
	if err != nil || len(raw)%aes.BlockSize != 0 {
		t.Fatalf("ciphertext = %q, %v", raw, err)
	}
	key := []byte("wxusrname2016cdn")
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plaintext := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, key).CryptBlocks(plaintext, raw)
	plaintext, err = pkcs7Unpad(plaintext, aes.BlockSize)
	if err != nil || string(plaintext) != "alice" {
		t.Fatalf("recipient plaintext = %q, %v", plaintext, err)
	}
	for _, bad := range []string{"", "bad recipient", "line\nbreak"} {
		if _, err := EncryptRecipient(bad); err == nil {
			t.Fatalf("recipient %q accepted", bad)
		}
	}
}

type fakeDoer struct {
	request  *http.Request
	body     []byte
	response []byte
	status   int
	err      error
}

func (f *fakeDoer) Do(request *http.Request) (*http.Response, error) {
	f.request = request
	f.body, _ = io.ReadAll(request.Body)
	if f.err != nil {
		return nil, f.err
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(f.response)),
		Header:     make(http.Header),
	}, nil
}

func TestCDNClientPost(t *testing.T) {
	config := wire.CDNConfig{
		Version:       7,
		UIN:           42,
		ClientVersion: 1,
		ClientOSType:  "UnifiedPCLinux x86_64",
		AuthKey:       []byte("auth"),
		ServerIPs:     []string{"1.2.3.4"},
	}
	client, err := NewCDNClient(config, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	responseFields := CdnFields{"ret": []byte("ok")}
	packedResponse, err := PackCDN(responseFields)
	if err != nil {
		t.Fatal(err)
	}
	doer := &fakeDoer{response: packedResponse}
	client.withDoer(doer).withBackoffs([]time.Duration{time.Millisecond})
	fields := CdnFields{"seq": []byte("1"), "foo": []byte("bar")}
	result, err := client.Post(context.Background(), "/uploadv3", fields)
	if err != nil {
		t.Fatal(err)
	}
	if string(result["ret"]) != "ok" {
		t.Fatalf("result = %+v", result)
	}
	if doer.request.URL.String() != "http://1.2.3.4:443/uploadv3" ||
		doer.request.Header.Get("C-Seq") != "1" ||
		doer.request.Header.Get("User-Agent") != "MicroMessenger Client" ||
		doer.request.Header.Get("Connection") != "" {
		t.Fatalf("request = %s, %+v", doer.request.URL, doer.request.Header)
	}
	expectedBody, _ := PackCDN(fields)
	if !bytes.Equal(doer.body, expectedBody) {
		t.Fatalf("body = %x, want %x", doer.body, expectedBody)
	}
	if _, err := client.Post(context.Background(), "/bad", fields); err == nil {
		t.Fatal("invalid path accepted")
	}
	if _, err := client.Post(context.Background(), "/uploadv3", CdnFields{"seq": []byte("0")}); err == nil {
		t.Fatal("zero sequence accepted")
	}
	client.withDoer(&fakeDoer{status: http.StatusBadGateway})
	if _, err := client.Post(context.Background(), "/uploadv3", fields); err == nil {
		t.Fatal("bad status accepted")
	}
	client.withDoer(&fakeDoer{response: make([]byte, MaxCDNBody+1)})
	if _, err := client.Post(context.Background(), "/uploadv3", fields); err == nil {
		t.Fatal("oversized response accepted")
	}
	client.withDoer(&fakeDoer{err: errors.New("transport")})
	if _, err := client.Post(context.Background(), "/uploadv3", fields); err == nil {
		t.Fatal("transport error accepted")
	}
}

type scriptedDoer struct {
	hosts []string
	fn    func(attempt int, req *http.Request) (*http.Response, error)
}

func (s *scriptedDoer) Do(req *http.Request) (*http.Response, error) {
	s.hosts = append(s.hosts, req.URL.Host)
	return s.fn(len(s.hosts)-1, req)
}

func TestCDNClientRetryAndFailover(t *testing.T) {
	config := wire.CDNConfig{
		Version:       7,
		UIN:           42,
		ClientVersion: 1,
		ClientOSType:  "UnifiedPCLinux x86_64",
		AuthKey:       []byte("auth"),
		ServerIPs:     []string{"1.2.3.4", "5.6.7.8"},
	}
	packedOK, err := PackCDN(CdnFields{"retcode": []byte("0")})
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewCDNClient(config, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	script := &scriptedDoer{
		fn: func(attempt int, _ *http.Request) (*http.Response, error) {
			if attempt == 0 {
				return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(packedOK))}, nil
		},
	}
	client.withDoer(script).withBackoffs([]time.Duration{time.Millisecond, time.Millisecond})
	reply, err := client.Post(context.Background(), "/uploadv3", CdnFields{"seq": []byte("1")})
	if err != nil || string(reply["retcode"]) != "0" {
		t.Fatalf("failover post = %+v, %v", reply, err)
	}
	if len(script.hosts) != 2 || script.hosts[0] != "1.2.3.4:443" || script.hosts[1] != "5.6.7.8:443" {
		t.Fatalf("hosts = %v", script.hosts)
	}

	// HTTP 403 is fatal and must not retry.
	fatal := &scriptedDoer{
		fn: func(int, *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	}
	client.withDoer(fatal)
	if _, err := client.Post(context.Background(), "/uploadv3", CdnFields{"seq": []byte("2")}); err == nil {
		t.Fatal("HTTP 403 accepted")
	}
	if len(fatal.hosts) != 1 {
		t.Fatalf("fatal 403 retried: %v", fatal.hosts)
	}
}

func TestCDNClientValidation(t *testing.T) {
	config := wire.CDNConfig{
		AuthKey: []byte("auth"), ClientOSType: "os", ServerIPs: []string{"127.0.0.1"},
	}
	if _, err := NewCDNClient(config, time.Second); err == nil {
		t.Fatal("private endpoint accepted")
	}
	config.ServerIPs = []string{"not-an-ip"}
	if _, err := NewCDNClient(config, time.Second); err == nil {
		t.Fatal("invalid endpoint accepted")
	}
}
