package tags

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

var (
	jpeg = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{7}, 40)...)
	png  = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{9}, 40)...)
)

func be32(n int) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, uint32(n)); return b }
func le32(n int) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, uint32(n)); return b }
func ss(n int) []byte {
	return []byte{byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}
}
func cat(bs ...[]byte) []byte {
	var out []byte
	for _, b := range bs {
		out = append(out, b...)
	}
	return out
}

func id3(ver byte, frames ...[]byte) []byte {
	body := cat(frames...)
	return cat([]byte{'I', 'D', '3', ver, 0, 0}, ss(len(body)), body, []byte{0xFF, 0xFB, 0x90, 0x00})
}

func apic(ver byte, kind byte, img []byte, utf16 bool) []byte {
	desc := []byte("x\x00")
	enc := byte(0)
	if utf16 {
		enc, desc = 1, []byte{0xFF, 0xFE, 'x', 0, 0, 0}
	}
	body := cat([]byte{enc}, []byte("image/jpeg\x00"), []byte{kind}, desc, img)
	size := be32(len(body))
	if ver == 4 {
		size = ss(len(body))
	}
	return cat([]byte("APIC"), size, []byte{0, 0}, body)
}

func mp4box(name string, payload ...[]byte) []byte {
	p := cat(payload...)
	return cat(be32(8+len(p)), []byte(name), p)
}

func flacPicture(kind int, img []byte) []byte {
	mime := "image/png"
	return cat(be32(kind), be32(len(mime)), []byte(mime), be32(0), be32(1), be32(1), be32(24), be32(0), be32(len(img)), img)
}

// oggPage wraps packets in one page (lacing values only, no CRC: the reader doesn't check it).
func oggPage(packets ...[]byte) []byte {
	var lacing, data []byte
	for _, p := range packets {
		n := len(p)
		for n >= 255 {
			lacing, n = append(lacing, 255), n-255
		}
		lacing = append(lacing, byte(n))
		data = append(data, p...)
	}
	h := cat([]byte("OggS"), make([]byte, 22), []byte{byte(len(lacing))})
	return cat(h, lacing, data)
}

func write(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCover(t *testing.T) {
	comment := func(magic string, fields ...string) []byte {
		out := cat([]byte(magic), le32(3), []byte("enc"), le32(len(fields)))
		for _, f := range fields {
			out = cat(out, le32(len(f)), []byte(f))
		}
		return out
	}
	picField := "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(flacPicture(3, png))
	cases := []struct {
		name string
		data []byte
		want []byte
		mime string
	}{
		{"v23.mp3", id3(3, apic(3, 0, png, false), apic(3, 3, jpeg, true)), jpeg, "image/jpeg"}, // the front cover wins
		{"v24.mp3", id3(4, apic(4, 0, png, false)), png, "image/png"},                           // else the first picture
		{"a.m4a", cat(mp4box("ftyp", []byte("M4A ")), mp4box("moov", mp4box("udta", mp4box("meta", []byte{0, 0, 0, 0},
			mp4box("ilst", mp4box("covr", mp4box("data", be32(13), be32(0), jpeg))))))), jpeg, "image/jpeg"},
		{"a.flac", cat([]byte("fLaC"), []byte{0, 0, 0, 2}, []byte{0, 0}, []byte{0x86}, []byte{0, byte(len(flacPicture(3, png)) >> 8), byte(len(flacPicture(3, png)))}, flacPicture(3, png)), png, "image/png"},
		{"a.ogg", cat(oggPage([]byte("\x01vorbis-id")), oggPage(comment("\x03vorbis", "TITLE=x", picField))), png, "image/png"},
		{"a.opus", cat(oggPage([]byte("OpusHead")), oggPage(comment("OpusTags", picField))), png, "image/png"},
	}
	for _, c := range cases {
		p, err := Cover(write(t, c.name, c.data))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !bytes.Equal(p.Data, c.want) || p.MIME != c.mime {
			t.Errorf("%s: got %d bytes %s", c.name, len(p.Data), p.MIME)
		}
	}
	for name, data := range map[string][]byte{
		"none.mp3": id3(3), "plain.mp3": {0xFF, 0xFB, 0x90, 0}, "x.wav": []byte("RIFF"), "short.flac": []byte("fLaC"),
		"none.m4a": mp4box("ftyp", []byte("M4A ")),
	} {
		if _, err := Cover(write(t, name, data)); err != ErrNone {
			t.Errorf("%s: %v, want ErrNone", name, err)
		}
	}
}
