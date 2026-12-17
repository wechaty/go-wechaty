package wire

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func pngBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		for y := 0; y < height; y++ {
			img.Set(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func baseCode(value uint64) []byte {
	base, _ := protobuf.Message(protobuf.Uint(1, value))
	return base
}

func TestDeviceProfile(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.DeviceID) != 16 || profile.DeviceID[0] != 'l' {
		t.Fatalf("device id = %q", profile.DeviceID)
	}
	if profile.ClientVersion != NativeClientVersion {
		t.Fatalf("client version = %d", profile.ClientVersion)
	}
	if err := profile.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*DeviceProfile{
		{DeviceID: []byte{1}, DeviceType: "x", ClientVersion: NativeClientVersion},
		{DeviceID: bytes.Repeat([]byte{1}, 16), DeviceType: "", ClientVersion: NativeClientVersion},
		{DeviceID: bytes.Repeat([]byte{1}, 16), DeviceType: "x", ClientVersion: 0},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("invalid profile accepted: %+v", bad)
		}
	}
}

func TestQRRequestShape(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	request, err := QRRequest(profile, "synthetic computer")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	baseRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		t.Fatal(err)
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		t.Fatal(err)
	}
	if version, _ := protobuf.Scalar(base, 4); int32(uint32(version)) != NativeClientVersion {
		t.Fatalf("client version = %d", int32(uint32(version)))
	}
	randomRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	random, err := protobuf.Unbuffer(randomRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(random) != 16 {
		t.Fatalf("random = %d bytes", len(random))
	}
	name, err := protobuf.Data(fields, 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(name) != "synthetic computer" {
		t.Fatalf("name = %q", name)
	}
}

func TestPollRequestShape(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	identifier := []byte("synthetic identifier")
	request, err := PollRequest(profile, identifier)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := protobuf.Data(fields, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, identifier) {
		t.Fatalf("identifier = %q", got)
	}
	if timestamp, err := protobuf.Scalar(fields, 4); err != nil || timestamp == 0 {
		t.Fatalf("timestamp = %d, %v", timestamp, err)
	}
}

func TestDecodeQR(t *testing.T) {
	imageBytes := pngBytes(t, 21, 21)
	identifier := []byte("synthetic identifier")
	notifyKey := bytes.Repeat([]byte{0x42}, 32)
	response, err := protobuf.Message(
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Buffer(imageBytes)),
		protobuf.Bytes(3, identifier),
		protobuf.Uint(4, 7),
		protobuf.Bytes(5, protobuf.Buffer(notifyKey)),
	)
	if err != nil {
		t.Fatal(err)
	}
	qr, err := DecodeQR(response)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(qr.Image, imageBytes) || !bytes.Equal(qr.Identifier, identifier) || !bytes.Equal(qr.NotifyKey, notifyKey) {
		t.Fatal("QR fields mismatch")
	}
	if qr.Width != 21 || qr.Height != 21 {
		t.Fatalf("dimensions = %dx%d", qr.Width, qr.Height)
	}

	rejected, _ := protobuf.Message(
		protobuf.Bytes(1, baseCode(5)),
		protobuf.Bytes(2, protobuf.Buffer(imageBytes)),
		protobuf.Bytes(3, identifier),
		protobuf.Uint(4, 7),
		protobuf.Bytes(5, protobuf.Buffer(notifyKey)),
	)
	var service *ServiceRejected
	if _, err := DecodeQR(rejected); !errors.As(err, &service) || service.Code != 5 {
		t.Fatalf("rejected error = %v", err)
	}

	badImage, _ := protobuf.Message(
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Buffer([]byte("not a png"))),
		protobuf.Bytes(3, identifier),
		protobuf.Uint(4, 7),
		protobuf.Bytes(5, protobuf.Buffer(notifyKey)),
	)
	if _, err := DecodeQR(badImage); err == nil {
		t.Fatal("bad image accepted")
	}

	small := pngBytes(t, 10, 10)
	smallResponse, _ := protobuf.Message(
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Buffer(small)),
		protobuf.Bytes(3, identifier),
		protobuf.Uint(4, 7),
		protobuf.Bytes(5, protobuf.Buffer(notifyKey)),
	)
	if _, err := DecodeQR(smallResponse); err == nil {
		t.Fatal("small image accepted")
	}
}

func encodePollNotify(t *testing.T, notify []byte, notifyKey []byte) []byte {
	t.Helper()
	ciphertext, err := nativecrypto.CBCEncrypt(notify, notifyKey)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := protobuf.Message(
		protobuf.Bytes(1, protobuf.Buffer(ciphertext)),
		protobuf.Uint(2, 0),
	)
	if err != nil {
		t.Fatal(err)
	}
	out, err := protobuf.Message(
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(3, pkg),
	)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDecodePoll(t *testing.T) {
	notifyKey := bytes.Repeat([]byte{0x24}, 16)
	credential3 := []byte("credential three")
	credential4 := []byte("credential four")
	for _, status := range []uint64{0, 1, 2} {
		notifyParts := [][]byte{
			protobuf.Uint(2, status),
		}
		if status == 2 {
			notifyParts = append(notifyParts,
				protobuf.Bytes(3, credential3),
				protobuf.Bytes(4, credential4),
			)
		}
		notify, err := protobuf.Message(notifyParts...)
		if err != nil {
			t.Fatal(err)
		}
		response, err := DecodePoll(encodePollNotify(t, notify, notifyKey), notifyKey)
		if err != nil {
			t.Fatal(err)
		}
		if !response.HasStatus || response.Status != uint32(status) {
			t.Fatalf("status = %+v", response)
		}
		if status == 2 {
			if !bytes.Equal(response.Credential3, credential3) || !bytes.Equal(response.Credential4, credential4) {
				t.Fatal("credentials mismatch")
			}
		}
	}
}

func TestDecodePollApprovalRequiresCredentials(t *testing.T) {
	notifyKey := bytes.Repeat([]byte{0x24}, 16)
	notify, _ := protobuf.Message(protobuf.Uint(2, 2))
	if _, err := DecodePoll(encodePollNotify(t, notify, notifyKey), notifyKey); err == nil {
		t.Fatal("approval without credentials accepted")
	}
}

func TestDecodePollLANChallenge(t *testing.T) {
	notifyKey := bytes.Repeat([]byte{0x24}, 16)
	notify, err := protobuf.Message(
		protobuf.Uint(2, 2),
		protobuf.Bytes(17, protobuf.Buffer(mustMessage(t, protobuf.Uint(1, 11)))),
	)
	if err != nil {
		t.Fatal(err)
	}
	response, err := DecodePoll(encodePollNotify(t, notify, notifyKey), notifyKey)
	if err != nil {
		t.Fatal(err)
	}
	if !response.LANChallenge {
		t.Fatal("LAN challenge not detected")
	}
	if response.HasStatus != true || response.Status != 2 {
		t.Fatalf("response = %+v", response)
	}
}

func TestDecodePollWithoutStatus(t *testing.T) {
	outer, err := protobuf.Message(protobuf.Bytes(1, baseCode(0)))
	if err != nil {
		t.Fatal(err)
	}
	response, err := DecodePoll(outer, []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if response.HasStatus {
		t.Fatalf("unexpected status: %+v", response)
	}
}

func TestManualAuthShape(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	c3 := []byte("credential three")
	c4 := []byte("credential four")
	keyInfo := []byte("synthetic key info")
	request, err := ManualAuth(profile, "synthetic computer", c3, c4, inner.Public(), keyInfo)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	rsaRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		t.Fatal(err)
	}
	rsa, err := protobuf.Decode(rsaRaw)
	if err != nil {
		t.Fatal(err)
	}
	ecdhRaw, err := protobuf.Data(rsa, 2)
	if err != nil {
		t.Fatal(err)
	}
	ecdh, err := protobuf.Decode(ecdhRaw)
	if err != nil {
		t.Fatal(err)
	}
	if curve, err := protobuf.Scalar(ecdh, 1); err != nil || curve != 713 {
		t.Fatalf("curve = %d, %v", curve, err)
	}
	pointRaw, err := protobuf.Data(ecdh, 2)
	if err != nil {
		t.Fatal(err)
	}
	point, err := protobuf.Unbuffer(pointRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(point, inner.Public()) {
		t.Fatal("point mismatch")
	}
	if !bytes.Equal(mustData(t, rsa, 3), c3) || !bytes.Equal(mustData(t, rsa, 4), c4) {
		t.Fatal("credentials mismatch")
	}
	aesRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	aes, err := protobuf.Decode(aesRaw)
	if err != nil {
		t.Fatal(err)
	}
	baseRaw, err := protobuf.Data(aes, 1)
	if err != nil {
		t.Fatal(err)
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		t.Fatal(err)
	}
	if task, err := protobuf.Scalar(base, 6); err != nil || task != 1 {
		t.Fatalf("task = %d, %v", task, err)
	}
	baseAuthRaw, err := protobuf.Data(aes, 2)
	if err != nil {
		t.Fatal(err)
	}
	baseAuth, err := protobuf.Decode(baseAuthRaw)
	if err != nil {
		t.Fatal(err)
	}
	keyInfoRaw, err := protobuf.Data(baseAuth, 5)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := protobuf.Unbuffer(keyInfoRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, keyInfo) {
		t.Fatal("key info mismatch")
	}
	if name, _ := protobuf.Data(aes, 8); string(name) != "synthetic computer" {
		t.Fatalf("name = %q", name)
	}
	if language, _ := protobuf.Data(aes, 19); string(language) != "0" {
		t.Fatalf("language = %q", language)
	}
}

func TestDecodeRedirect(t *testing.T) {
	entry := func(source, target string) []byte {
		out, err := protobuf.Message(
			protobuf.Bytes(1, []byte(source)),
			protobuf.Bytes(2, []byte(target)),
		)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	hosts, err := protobuf.Message(
		protobuf.Bytes(2, entry("long.weixin.qq.com", "long2.weixin.qq.com")),
		protobuf.Bytes(2, entry("short.weixin.qq.com", "short2.weixin.qq.com")),
	)
	if err != nil {
		t.Fatal(err)
	}
	network, err := protobuf.Message(protobuf.Bytes(1, hosts))
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Message(protobuf.Bytes(5, network))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := protobuf.Decode(fields)
	if err != nil {
		t.Fatal(err)
	}
	longHost, shortHost, err := DecodeRedirect(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if longHost != "long2.weixin.qq.com" || shortHost != "short2.weixin.qq.com" {
		t.Fatalf("redirect = %s/%s", longHost, shortHost)
	}

	badHosts, _ := protobuf.Message(
		protobuf.Bytes(2, entry("long.weixin.qq.com", "evil.test")),
		protobuf.Bytes(2, entry("short.weixin.qq.com", "short2.weixin.qq.com")),
	)
	badNetwork, _ := protobuf.Message(protobuf.Bytes(1, badHosts))
	badFields, _ := protobuf.Message(protobuf.Bytes(5, badNetwork))
	badDecoded, _ := protobuf.Decode(badFields)
	if _, _, err := DecodeRedirect(badDecoded); err == nil {
		t.Fatal("invalid redirect host accepted")
	}
}

func mustMessage(t *testing.T, parts ...[]byte) []byte {
	t.Helper()
	out, err := protobuf.Message(parts...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustData(t *testing.T, fields []protobuf.Field, number uint32) []byte {
	t.Helper()
	out, err := protobuf.Data(fields, number)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPushLoginShape(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	token := bytes.Repeat([]byte{0x11}, 64)
	publicKey := []byte("-----BEGIN PUBLIC KEY-----\nsynthetic\n-----END PUBLIC KEY-----\n")
	request, err := PushLogin(profile, "wxid_synthetic", token, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if name, err := protobuf.Data(fields, 2); err != nil || string(name) != "wxid_synthetic" {
		t.Fatalf("username = %q, %v", name, err)
	}
	if random, err := protobuf.Data(fields, 4); err != nil || len(random) != 32 {
		t.Fatalf("random = %d, %v", len(random), err)
	}
	random16, err := protobuf.Unbuffer(mustData(t, fields, 5))
	if err != nil || len(random16) != 16 {
		t.Fatalf("random16 = %d, %v", len(random16), err)
	}
	if mode, err := protobuf.Scalar(fields, 6); err != nil || mode != 3 {
		t.Fatalf("mode = %d, %v", mode, err)
	}
	sentToken, err := protobuf.Unbuffer(mustData(t, fields, 8))
	if err != nil || !bytes.Equal(sentToken, token) {
		t.Fatalf("token mismatch, %v", err)
	}
	sentKey, err := protobuf.Unbuffer(mustData(t, fields, 10))
	if err != nil || !bytes.Equal(sentKey, publicKey) {
		t.Fatalf("public key mismatch, %v", err)
	}
	if value, err := protobuf.Scalar(fields, 12); err != nil || value != 1 {
		t.Fatalf("field 12 = %d, %v", value, err)
	}
}

func TestDecodePush(t *testing.T) {
	identifier := bytes.Repeat([]byte{0x21}, 20)
	notifyKey := bytes.Repeat([]byte{0x22}, 16)
	response := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, identifier),
		protobuf.Bytes(3, protobuf.Buffer(notifyKey)),
	)
	push, err := DecodePush(response)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(push.Identifier, identifier) || !bytes.Equal(push.NotifyKey, notifyKey) {
		t.Fatalf("push = %+v", push)
	}
	rejected := mustMessage(t, protobuf.Bytes(1, baseCode(7)), protobuf.Bytes(2, identifier), protobuf.Bytes(3, protobuf.Buffer(notifyKey)))
	var service *ServiceRejected
	if _, err := DecodePush(rejected); !errors.As(err, &service) || service.Code != 7 {
		t.Fatalf("rejected error = %v", err)
	}
	if _, err := DecodePush(mustMessage(t, protobuf.Bytes(1, baseCode(0)), protobuf.Bytes(2, []byte{1}), protobuf.Bytes(3, protobuf.Buffer(notifyKey)))); err == nil {
		t.Fatal("short identifier accepted")
	}
}

func TestAutoAuthRequestShape(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	part1 := bytes.Repeat([]byte{0x31}, 32)
	part2 := bytes.Repeat([]byte{0x32}, 16)
	token := mustMessage(t,
		protobuf.Bytes(1, protobuf.Buffer(part1)),
		protobuf.Bytes(2, protobuf.Buffer(part2)),
	)
	keyInfo := []byte("key-info")
	point := bytes.Repeat([]byte{0x41}, 57)
	point[0] = 4
	request, err := AutoAuthRequest(profile, 12345, token, keyInfo, "go-wechaty", point)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	rsa, err := protobuf.Decode(mustData(t, fields, 1))
	if err != nil {
		t.Fatal(err)
	}
	gotPart1, err := protobuf.Unbuffer(mustData(t, rsa, 2))
	if err != nil || !bytes.Equal(gotPart1, part1) {
		t.Fatalf("part1 mismatch, %v", err)
	}
	ecdh, err := protobuf.Decode(mustData(t, rsa, 3))
	if err != nil {
		t.Fatal(err)
	}
	if curve, err := protobuf.Scalar(ecdh, 1); err != nil || curve != 713 {
		t.Fatalf("curve = %d, %v", curve, err)
	}
	gotPoint, err := protobuf.Unbuffer(mustData(t, ecdh, 2))
	if err != nil || !bytes.Equal(gotPoint, point) {
		t.Fatalf("point mismatch, %v", err)
	}
	aes, err := protobuf.Decode(mustData(t, fields, 2))
	if err != nil {
		t.Fatal(err)
	}
	base, err := protobuf.Decode(mustData(t, aes, 1))
	if err != nil {
		t.Fatal(err)
	}
	if uin, err := protobuf.Scalar(base, 2); err != nil || uin != 12345 {
		t.Fatalf("uin = %d, %v", uin, err)
	}
	if task, err := protobuf.Scalar(base, 6); err != nil || task != 12 {
		t.Fatalf("task = %d, %v", task, err)
	}
	gotTokenSection, err := protobuf.Data(aes, 3)
	if err != nil {
		t.Fatal(err)
	}
	gotToken, err := protobuf.Unbuffer(gotTokenSection)
	if err != nil || !bytes.Equal(gotToken, token) {
		t.Fatalf("token mismatch, %v", err)
	}
	baseAuth, err := protobuf.Decode(mustData(t, aes, 2))
	if err != nil {
		t.Fatal(err)
	}
	gotKeyInfo, err := protobuf.Unbuffer(mustData(t, baseAuth, 5))
	if err != nil || !bytes.Equal(gotKeyInfo, keyInfo) {
		t.Fatalf("key info mismatch, %v", err)
	}
	if name, err := protobuf.Data(aes, 9); err != nil || string(name) != "go-wechaty" {
		t.Fatalf("computer = %q, %v", name, err)
	}
}
