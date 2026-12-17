package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

type fakePoster struct {
	fields []CdnFields
	reply  func(CdnFields) (CdnFields, error)
}

func (f *fakePoster) Post(_ context.Context, _ string, fields CdnFields) (CdnFields, error) {
	f.fields = append(f.fields, fields)
	if f.reply != nil {
		return f.reply(fields)
	}
	return CdnFields{
		"retcode": []byte("0"),
		"seq":     fields["seq"],
		"fileid":  []byte("file-id"),
	}, nil
}

func uploadConfig() wire.CDNConfig {
	return wire.CDNConfig{
		Version: 1, UIN: 42, ClientVersion: 2, ClientOSType: "os",
		AuthKey: []byte("auth"), ServerIPs: []string{"1.2.3.4"},
	}
}

func preparedFile(t *testing.T, raw []byte) *PreparedUpload {
	t.Helper()
	prepared, err := PrepareUpload(raw, MediaFile, "file.bin", "alice",
		[]byte("0123456789abcdef"), strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func TestPrepareUpload(t *testing.T) {
	raw := []byte("hello")
	prepared := preparedFile(t, raw)
	digest := md5.Sum(raw)
	if len(prepared.Encrypted) != 16 ||
		prepared.PlaintextBytes != 5 || prepared.MD5 != hex.EncodeToString(digest[:]) ||
		prepared.FileName != "file.bin" || prepared.Destination != "alice" {
		t.Fatalf("prepared = %+v", prepared)
	}
	if _, err := PrepareUpload(nil, MediaFile, "file.bin", "alice", prepared.AESKey, prepared.FileKey); err == nil {
		t.Fatal("empty file accepted")
	}
	if _, err := PrepareUpload(raw, MediaFile, "../file", "alice", prepared.AESKey, prepared.FileKey); err == nil {
		t.Fatal("path filename accepted")
	}
	if _, err := PrepareUpload(raw, MediaFile, "file.bin", "bad recipient", prepared.AESKey, prepared.FileKey); err == nil {
		t.Fatal("invalid recipient accepted")
	}
	if _, err := PrepareUpload(raw, MediaFile, "file.bin", "alice", []byte("short"), prepared.FileKey); err == nil {
		t.Fatal("short key accepted")
	}
	if _, err := PrepareUpload(raw, MediaFile, "file.bin", "alice", prepared.AESKey, "not-hex"); err == nil {
		t.Fatal("invalid file key accepted")
	}
}

func TestUpload(t *testing.T) {
	prepared := preparedFile(t, []byte("hello"))
	poster := &fakePoster{}
	result, err := Upload(context.Background(), poster, uploadConfig(), prepared)
	if err != nil || result.FileID != "file-id" || len(poster.fields) != 1 {
		t.Fatalf("upload = %+v, %+v, %v", result, poster.fields, err)
	}
	fields := poster.fields[0]
	if string(fields["touser"][:5]) != "@cdn2" ||
		string(fields["filekey"]) != prepared.FileKey ||
		string(fields["localname"]) != "file.bin" ||
		string(fields["rawtotalsize"]) != "5" ||
		!bytes.Equal(fields["filedata"], prepared.Encrypted) ||
		string(fields["filetype"]) != "5" {
		t.Fatalf("fields = %+v", fields)
	}
	if string(fields["authkey"]) != "auth" || string(fields["clientostype"]) != "os" {
		t.Fatalf("config fields = %q/%q", fields["authkey"], fields["clientostype"])
	}
}

func TestUploadMultipleChunks(t *testing.T) {
	raw := bytes.Repeat([]byte("a"), uploadChunkBytes+100)
	prepared := preparedFile(t, raw)
	poster := &fakePoster{}
	result, err := Upload(context.Background(), poster, uploadConfig(), prepared)
	if err != nil || result.FileID != "file-id" || len(poster.fields) != 2 {
		t.Fatalf("upload = %+v, %d, %v", result, len(poster.fields), err)
	}
	if string(poster.fields[0]["seq"]) != "1" || string(poster.fields[1]["seq"]) != "2" ||
		string(poster.fields[0]["rangestart"]) != "0" ||
		string(poster.fields[1]["rangestart"]) != "65536" {
		t.Fatalf("range fields = %q/%q/%q", poster.fields[0]["seq"], poster.fields[1]["seq"], poster.fields[1]["rangestart"])
	}
}

func TestUploadFailures(t *testing.T) {
	prepared := preparedFile(t, []byte("hello"))
	config := uploadConfig()
	cases := []struct {
		name  string
		reply func(CdnFields) (CdnFields, error)
	}{
		{"rejected", func(CdnFields) (CdnFields, error) {
			return CdnFields{"retcode": []byte("7")}, nil
		}},
		{"missing retcode", func(CdnFields) (CdnFields, error) {
			return CdnFields{"fileid": []byte("id")}, nil
		}},
		{"correlation", func(CdnFields) (CdnFields, error) {
			return CdnFields{"retcode": []byte("0"), "seq": []byte("9"), "fileid": []byte("id")}, nil
		}},
		{"invalid file id", func(CdnFields) (CdnFields, error) {
			return CdnFields{"retcode": []byte("0"), "fileid": []byte("bad id")}, nil
		}},
		{"missing file id", func(CdnFields) (CdnFields, error) {
			return CdnFields{"retcode": []byte("0")}, nil
		}},
		{"transport", func(CdnFields) (CdnFields, error) {
			return nil, errors.New("transport")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			poster := &fakePoster{reply: c.reply}
			_, err := Upload(context.Background(), poster, config, prepared)
			if err == nil {
				t.Fatal("failure accepted")
			}
			if c.name == "rejected" {
				var rejected *ServiceRejected
				if !errors.As(err, &rejected) || rejected.Code != 7 {
					t.Fatalf("rejection = %v", err)
				}
			}
		})
	}
	if _, err := Upload(context.Background(), &fakePoster{}, config, nil); err == nil {
		t.Fatal("nil prepared upload accepted")
	}
}

func TestUploadHonorsContext(t *testing.T) {
	prepared := preparedFile(t, bytes.Repeat([]byte("a"), uploadChunkBytes+100))
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	poster := &fakePoster{}
	if _, err := Upload(cancelled, poster, uploadConfig(), prepared); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled upload = %v", err)
	}
	if len(poster.fields) != 0 {
		t.Fatalf("cancelled upload posted %d chunks", len(poster.fields))
	}

	ctx, cancel := context.WithCancel(context.Background())
	poster = &fakePoster{reply: func(fields CdnFields) (CdnFields, error) {
		cancel()
		return CdnFields{"retcode": []byte("0"), "seq": fields["seq"], "fileid": []byte("file-id")}, nil
	}}
	if _, err := Upload(ctx, poster, uploadConfig(), prepared); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-upload cancel = %v", err)
	}
	if len(poster.fields) != 1 {
		t.Fatalf("mid-upload cancel posted %d chunks", len(poster.fields))
	}
}
