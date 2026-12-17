package wire

import (
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func cdnTestReply(t *testing.T, uin uint64, ip string) []byte {
	t.Helper()
	group := mustMessage(t,
		protobuf.Uint(1, 7),
		protobuf.Uint(2, uin),
		protobuf.Bytes(8, protobuf.Buffer([]byte("auth-key"))),
		protobuf.Bytes(6, mustMessage(t, protobuf.Bytes(1, []byte(ip)))),
	)
	return mustMessage(t, protobuf.Bytes(1, baseCode(0)), protobuf.Bytes(2, group))
}

func TestCDNConfig(t *testing.T) {
	version := NativeClientVersion
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: version,
	}
	request, err := CDNConfigRequest(profile, 42)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := protobuf.Data(fields, 1); err != nil {
		t.Fatal(err)
	}
	config, err := DecodeCDNConfig(cdnTestReply(t, 42, "1.2.3.4"), 42, NativeClientVersion, profile.DeviceType)
	if err != nil {
		t.Fatal(err)
	}
	if config.Version != 7 || config.UIN != 42 || string(config.AuthKey) != "auth-key" ||
		len(config.ServerIPs) != 1 || config.ServerIPs[0] != "1.2.3.4" ||
		config.ClientVersion != uint32(version) ||
		config.ClientOSType != profile.DeviceType {
		t.Fatalf("config = %+v", config)
	}

	if _, err := DecodeCDNConfig(cdnTestReply(t, 43, "1.2.3.4"), 42, NativeClientVersion, profile.DeviceType); err == nil {
		t.Fatal("account mismatch accepted")
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "0.0.0.0"} {
		if _, err := DecodeCDNConfig(cdnTestReply(t, 42, ip), 42, NativeClientVersion, profile.DeviceType); err == nil {
			t.Fatalf("private endpoint %s accepted", ip)
		}
	}
	_, err = DecodeCDNConfig(mustMessage(t,
		protobuf.Bytes(1, baseCode(5)),
		protobuf.Bytes(2, mustMessage(t)),
	), 42, NativeClientVersion, profile.DeviceType)
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 5 {
		t.Fatalf("rejection = %v", err)
	}
	if _, err := DecodeCDNConfig(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, mustMessage(t,
			protobuf.Uint(1, 7),
			protobuf.Uint(2, 42),
			protobuf.Bytes(8, protobuf.Buffer(nil)),
			protobuf.Bytes(6, mustMessage(t, protobuf.Bytes(1, []byte("1.2.3.4")))),
		)),
	), 42, NativeClientVersion, profile.DeviceType); err == nil {
		t.Fatal("empty auth key accepted")
	}
}
