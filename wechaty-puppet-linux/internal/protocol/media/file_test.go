package media

import (
	"encoding/hex"
	"strings"
	"testing"
)

func filePrepared(t *testing.T, name string, raw []byte) *PreparedUpload {
	t.Helper()
	prepared, err := PrepareUpload(raw, MediaFile, name, "alice",
		[]byte("0123456789abcdef"), strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func TestFileXML(t *testing.T) {
	prepared := filePrepared(t, "example&.txt", []byte("hello"))
	content, err := FileXML("alice", prepared, UploadedFile{
		FileID: "file-id", MD5: prepared.MD5, SHA256: prepared.SHA256,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `<appmsg appid="" sdkver="0">` +
		`<title>example&amp;.txt</title><des></des><action></action><type>6</type>` +
		`<showtype>0</showtype><soundtype>0</soundtype>` +
		`<mediatagname></mediatagname><messageext></messageext><messageaction></messageaction>` +
		`<content></content><contentattr>0</contentattr>` +
		`<url></url><lowurl></lowurl><dataurl></dataurl><lowdataurl></lowdataurl>` +
		`<appattach><totallen>5</totallen><attachid></attachid><emoticonmd5></emoticonmd5>` +
		`<fileext>txt</fileext><cdnattachurl>file-id</cdnattachurl>` +
		`<aeskey>` + hex.EncodeToString(prepared.AESKey) + `</aeskey><encryver>1</encryver></appattach>` +
		`<extinfo></extinfo><sourceusername></sourceusername><sourcedisplayname></sourcedisplayname>` +
		`<thumburl></thumburl><md5>` + prepared.MD5 + `</md5><statextstr></statextstr></appmsg>` +
		`<fromusername>alice</fromusername>`
	if content != want {
		t.Fatalf("content = %q\nwant   = %q", content, want)
	}

	escaped := filePrepared(t, `a<b&>"c'.txt`, []byte("data"))
	content, err = FileXML("alice", escaped, UploadedFile{FileID: "id", MD5: escaped.MD5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, `<title>a&lt;b&amp;&gt;&quot;c&apos;.txt</title>`) {
		t.Fatalf("escaped content = %q", content)
	}

	upper := *prepared
	upper.MD5 = strings.ToUpper(prepared.MD5)
	content, err = FileXML("alice", &upper, UploadedFile{FileID: "id", MD5: upper.MD5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "<md5>"+prepared.MD5+"</md5>") {
		t.Fatalf("uppercase MD5 content = %q", content)
	}
}

func TestFileXMLInvalid(t *testing.T) {
	prepared := filePrepared(t, "file.bin", []byte("hello"))
	uploaded := UploadedFile{FileID: "file-id", MD5: prepared.MD5}
	if _, err := FileXML("", prepared, uploaded); err == nil {
		t.Fatal("empty sender accepted")
	}
	if _, err := FileXML("bad\nsender", prepared, uploaded); err == nil {
		t.Fatal("control sender accepted")
	}
	if _, err := FileXML("alice", nil, uploaded); err == nil {
		t.Fatal("nil upload accepted")
	}
	if _, err := FileXML("alice", prepared, UploadedFile{FileID: "", MD5: prepared.MD5}); err == nil {
		t.Fatal("missing file id accepted")
	}
	if _, err := FileXML("alice", prepared, UploadedFile{FileID: "bad\nid", MD5: prepared.MD5}); err == nil {
		t.Fatal("control file id accepted")
	}
	if _, err := FileXML("alice", prepared, UploadedFile{FileID: "id", MD5: strings.Repeat("0", 32)}); err == nil {
		t.Fatal("MD5 mismatch accepted")
	}
	if _, err := FileXML("alice", prepared, UploadedFile{FileID: "id", MD5: "not-md5"}); err == nil {
		t.Fatal("invalid uploaded MD5 accepted")
	}
	for _, name := range []string{"", ".", "..", "../file.bin", "bad\nname"} {
		invalid := *prepared
		invalid.FileName = name
		if _, err := FileXML("alice", &invalid, uploaded); err == nil {
			t.Fatalf("invalid filename %q accepted", name)
		}
	}
}
