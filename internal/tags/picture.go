// Package tags reads the front cover embedded in an audio file: ID3v2 (MP3), MP4/M4A, FLAC and Ogg (Vorbis, Opus).
// It reads only as much of the file as the tags take.
package tags

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrNone: the file has no embedded picture (or one this package can't read).
var ErrNone = errors.New("tags: no embedded picture")

const maxTag = 32 << 20 // a tag bigger than this isn't read

// Picture is an embedded image: its bytes and MIME type (image/jpeg or image/png).
type Picture struct {
	Data []byte
	MIME string
}

// Cover returns the file's front cover, or else its first picture.
func Cover(path string) (Picture, error) {
	f, err := os.Open(path)
	if err != nil {
		return Picture{}, err
	}
	defer f.Close()
	var p Picture
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp3":
		p, err = id3Cover(f)
	case ".m4a", ".mp4", ".m4b":
		p, err = mp4Cover(f)
	case ".flac":
		p, err = flacCover(f)
	case ".ogg", ".oga", ".opus":
		p, err = oggCover(f)
	default:
		return Picture{}, ErrNone
	}
	if err != nil {
		return Picture{}, err
	}
	if len(p.Data) == 0 {
		return Picture{}, ErrNone
	}
	p.MIME = sniff(p.Data, p.MIME)
	if p.MIME == "" {
		return Picture{}, ErrNone
	}
	return p, nil
}

// sniff trusts the bytes over the tag's MIME field; "" for anything but JPEG and PNG.
func sniff(b []byte, declared string) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	}
	_ = declared
	return ""
}

// ---------------------------------------------------------------- ID3v2

func syncsafe(b []byte) int { return int(b[0])<<21 | int(b[1])<<14 | int(b[2])<<7 | int(b[3]) }

func id3Cover(r io.Reader) (Picture, error) {
	head := make([]byte, 10)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:3]) != "ID3" {
		return Picture{}, ErrNone
	}
	ver, flags, size := head[3], head[5], syncsafe(head[6:10])
	if size > maxTag || ver < 2 || ver > 4 {
		return Picture{}, ErrNone
	}
	tag := make([]byte, size)
	if _, err := io.ReadFull(r, tag); err != nil {
		return Picture{}, ErrNone
	}
	if flags&0x80 != 0 && ver < 4 { // whole-tag unsynchronisation (v2.2, v2.3)
		tag = bytes.ReplaceAll(tag, []byte{0xFF, 0x00}, []byte{0xFF})
	}
	i := 0
	if flags&0x40 != 0 && ver >= 3 && len(tag) >= 4 { // extended header
		n := int(binary.BigEndian.Uint32(tag[:4]))
		if ver == 4 {
			n = syncsafe(tag[:4])
		} else {
			n += 4
		}
		i = n
	}
	var first Picture
	for i < len(tag) {
		var id string
		var n, hdr int
		var fflags uint16
		if ver == 2 {
			if i+6 > len(tag) {
				break
			}
			id, n, hdr = string(tag[i:i+3]), int(tag[i+3])<<16|int(tag[i+4])<<8|int(tag[i+5]), 6
		} else {
			if i+10 > len(tag) {
				break
			}
			id = string(tag[i : i+4])
			if ver == 4 {
				n = syncsafe(tag[i+4 : i+8])
			} else {
				n = int(binary.BigEndian.Uint32(tag[i+4 : i+8]))
			}
			fflags, hdr = binary.BigEndian.Uint16(tag[i+8:i+10]), 10
		}
		if id[0] == 0 || n <= 0 || i+hdr+n > len(tag) {
			break
		}
		body := tag[i+hdr : i+hdr+n]
		i += hdr + n
		if id != "APIC" && id != "PIC" {
			continue
		}
		if ver == 4 {
			if fflags&0x0001 != 0 && len(body) >= 4 { // data length indicator
				body = body[4:]
			}
			if fflags&0x0002 != 0 {
				body = bytes.ReplaceAll(body, []byte{0xFF, 0x00}, []byte{0xFF})
			}
			if fflags&0x000C != 0 { // compressed or encrypted
				continue
			}
		}
		p, kind, ok := parseAPIC(body, id == "PIC")
		if !ok {
			continue
		}
		if kind == 3 {
			return p, nil
		}
		if first.Data == nil {
			first = p
		}
	}
	return first, nil
}

// parseAPIC: encoding, MIME (or a 3-letter format in v2.2), picture type, description, data.
func parseAPIC(b []byte, v22 bool) (Picture, byte, bool) {
	if len(b) < 4 {
		return Picture{}, 0, false
	}
	enc := b[0]
	rest := b[1:]
	var mime string
	if v22 {
		mime, rest = strings.ToLower(string(rest[:3])), rest[3:]
	} else {
		k := bytes.IndexByte(rest, 0)
		if k < 0 {
			return Picture{}, 0, false
		}
		mime, rest = strings.ToLower(string(rest[:k])), rest[k+1:]
	}
	if len(rest) < 1 {
		return Picture{}, 0, false
	}
	kind := rest[0]
	rest = rest[1:]
	// the description ends with a NUL (two in UTF-16)
	if enc == 1 || enc == 2 {
		k := 0
		for ; k+1 < len(rest); k += 2 {
			if rest[k] == 0 && rest[k+1] == 0 {
				break
			}
		}
		if k+2 > len(rest) {
			return Picture{}, 0, false
		}
		rest = rest[k+2:]
	} else {
		k := bytes.IndexByte(rest, 0)
		if k < 0 {
			return Picture{}, 0, false
		}
		rest = rest[k+1:]
	}
	return Picture{Data: rest, MIME: mime}, kind, true
}

// ---------------------------------------------------------------- MP4

func mp4Cover(f *os.File) (Picture, error) {
	fi, err := f.Stat()
	if err != nil {
		return Picture{}, err
	}
	// moov -> udta -> meta (a full box: 4 bytes of version and flags first) -> ilst -> covr -> data
	moov, ok := findBox(f, 0, fi.Size(), "moov")
	if !ok {
		return Picture{}, ErrNone
	}
	udta, ok := findBox(f, moov.start, moov.end, "udta")
	if !ok {
		return Picture{}, ErrNone
	}
	meta, ok := findBox(f, udta.start, udta.end, "meta")
	if !ok {
		return Picture{}, ErrNone
	}
	ilst, ok := findBox(f, meta.start+4, meta.end, "ilst")
	if !ok {
		return Picture{}, ErrNone
	}
	covr, ok := findBox(f, ilst.start, ilst.end, "covr")
	if !ok {
		return Picture{}, ErrNone
	}
	data, ok := findBox(f, covr.start, covr.end, "data")
	if !ok || data.end-data.start < 8 || data.end-data.start > maxTag {
		return Picture{}, ErrNone
	}
	b := make([]byte, data.end-data.start)
	if _, err := f.ReadAt(b, data.start); err != nil {
		return Picture{}, ErrNone
	}
	return Picture{Data: b[8:]}, nil // type indicator and locale first
}

type box struct{ start, end int64 } // the box's payload

func findBox(f *os.File, from, to int64, name string) (box, bool) {
	hdr := make([]byte, 16)
	for pos := from; pos+8 <= to; {
		if _, err := f.ReadAt(hdr[:8], pos); err != nil {
			return box{}, false
		}
		size, kind, h := int64(binary.BigEndian.Uint32(hdr[:4])), string(hdr[4:8]), int64(8)
		if size == 1 {
			if _, err := f.ReadAt(hdr[8:16], pos+8); err != nil {
				return box{}, false
			}
			size, h = int64(binary.BigEndian.Uint64(hdr[8:16])), 16
		} else if size == 0 {
			size = to - pos
		}
		if size < h || pos+size > to {
			return box{}, false
		}
		if kind == name {
			return box{pos + h, pos + size}, true
		}
		pos += size
	}
	return box{}, false
}

// ---------------------------------------------------------------- FLAC

func flacCover(r io.Reader) (Picture, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return Picture{}, ErrNone
	}
	if string(head[:3]) == "ID3" { // an ID3v2 tag in front: skip it
		rest := make([]byte, 6)
		if _, err := io.ReadFull(r, rest); err != nil {
			return Picture{}, ErrNone
		}
		if _, err := io.CopyN(io.Discard, r, int64(syncsafe(rest[2:6]))); err != nil {
			return Picture{}, ErrNone
		}
		if _, err := io.ReadFull(r, head); err != nil {
			return Picture{}, ErrNone
		}
	}
	if string(head) != "fLaC" {
		return Picture{}, ErrNone
	}
	var first Picture
	for {
		bh := make([]byte, 4)
		if _, err := io.ReadFull(r, bh); err != nil {
			return first, nil
		}
		last, kind, n := bh[0]&0x80 != 0, bh[0]&0x7F, int(bh[1])<<16|int(bh[2])<<8|int(bh[3])
		if kind == 6 && n <= maxTag {
			b := make([]byte, n)
			if _, err := io.ReadFull(r, b); err != nil {
				return first, nil
			}
			if p, ptype, ok := parseFlacPicture(b); ok {
				if ptype == 3 {
					return p, nil
				}
				if first.Data == nil {
					first = p
				}
			}
		} else if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
			return first, nil
		}
		if last {
			return first, nil
		}
	}
}

// parseFlacPicture reads a METADATA_BLOCK_PICTURE (FLAC's, and base64 in Vorbis comments).
func parseFlacPicture(b []byte) (Picture, uint32, bool) {
	u32 := func(i int) (uint32, bool) {
		if i+4 > len(b) {
			return 0, false
		}
		return binary.BigEndian.Uint32(b[i : i+4]), true
	}
	ptype, ok := u32(0)
	if !ok {
		return Picture{}, 0, false
	}
	ml, ok := u32(4)
	if !ok || 8+int(ml) > len(b) {
		return Picture{}, 0, false
	}
	mime := string(b[8 : 8+ml])
	i := 8 + int(ml)
	dl, ok := u32(i)
	if !ok {
		return Picture{}, 0, false
	}
	i += 4 + int(dl) + 16 // description, width, height, depth, colours
	n, ok := u32(i)
	if !ok || i+4+int(n) > len(b) {
		return Picture{}, 0, false
	}
	return Picture{Data: b[i+4 : i+4+int(n)], MIME: mime}, ptype, true
}

// ---------------------------------------------------------------- Ogg (Vorbis, Opus)

// oggCover reads the comment header (the second packet) and its METADATA_BLOCK_PICTURE.
func oggCover(r io.Reader) (Picture, error) {
	var packets [][]byte
	var cur []byte
	total := 0
	for len(packets) < 2 {
		h := make([]byte, 27)
		if _, err := io.ReadFull(r, h); err != nil || string(h[:4]) != "OggS" {
			return Picture{}, ErrNone
		}
		segs := make([]byte, h[26])
		if _, err := io.ReadFull(r, segs); err != nil {
			return Picture{}, ErrNone
		}
		for _, l := range segs {
			b := make([]byte, l)
			if _, err := io.ReadFull(r, b); err != nil {
				return Picture{}, ErrNone
			}
			cur = append(cur, b...)
			total += int(l)
			if total > maxTag {
				return Picture{}, ErrNone
			}
			if l < 255 {
				packets = append(packets, cur)
				cur = nil
				if len(packets) == 2 {
					break
				}
			}
		}
	}
	c := packets[1]
	switch {
	case bytes.HasPrefix(c, []byte("\x03vorbis")):
		c = c[7:]
	case bytes.HasPrefix(c, []byte("OpusTags")):
		c = c[8:]
	default:
		return Picture{}, ErrNone
	}
	u32 := func() (int, bool) {
		if len(c) < 4 {
			return 0, false
		}
		v := int(binary.LittleEndian.Uint32(c[:4]))
		c = c[4:]
		return v, true
	}
	vl, ok := u32()
	if !ok || vl > len(c) {
		return Picture{}, ErrNone
	}
	c = c[vl:]
	n, ok := u32()
	if !ok {
		return Picture{}, ErrNone
	}
	var first Picture
	for k := 0; k < n; k++ {
		l, ok := u32()
		if !ok || l > len(c) {
			break
		}
		field := c[:l]
		c = c[l:]
		name, val, found := bytes.Cut(field, []byte("="))
		if !found || !strings.EqualFold(string(name), "METADATA_BLOCK_PICTURE") {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(string(val))
		if err != nil {
			continue
		}
		if p, ptype, ok := parseFlacPicture(raw); ok {
			if ptype == 3 {
				return p, nil
			}
			if first.Data == nil {
				first = p
			}
		}
	}
	return first, nil
}
