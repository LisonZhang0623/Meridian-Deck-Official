package core

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func mp4TestBox(kind string, payload []byte) []byte {
	box := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))
	box = append(box, kind...)
	return append(box, payload...)
}

func TestMP4DurationLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		version  byte
		duration uint64
		valid    bool
	}{
		{"short", 0, 2500, true},
		{"exactly-one-minute", 0, 60000, true},
		{"long", 0, 60001, false},
		{"64-bit-duration", 1, 60000, true},
		{"64-bit-long", 1, 1 << 35, false},
		{"unknown-duration", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mvhd := make([]byte, 32)
			mvhd[0] = tc.version
			if tc.version == 0 {
				binary.BigEndian.PutUint32(mvhd[12:], 1000)
				binary.BigEndian.PutUint32(mvhd[16:], uint32(tc.duration))
			} else {
				binary.BigEndian.PutUint32(mvhd[20:], 1000)
				binary.BigEndian.PutUint64(mvhd[24:], tc.duration)
			}
			data := mp4TestBox("ftyp", []byte("isom"))
			data = append(data, mp4TestBox("mdat", make([]byte, 512))...)
			data = append(data, mp4TestBox("moov", mp4TestBox("mvhd", mvhd))...)
			err := inspectMP4(bytes.NewReader(data), int64(len(data)))
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
			// A truncated parent must never be used as a valid duration source.
			truncated := data[:len(data)-1]
			if err := inspectMP4(bytes.NewReader(truncated), int64(len(truncated))); err == nil {
				t.Fatal("accepted a truncated container")
			}
		})
	}
	data := []byte("not an MP4")
	if err := inspectMP4(bytes.NewReader(data), int64(len(data))); err == nil || !strings.Contains(err.Error(), "MP4") {
		t.Fatalf("invalid header: %v", err)
	}
}
