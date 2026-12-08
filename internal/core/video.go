package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/pkg/sftp"
)

const MaxVideoDuration = 60 * time.Second

const maxVideoBoxes = 4096

type mp4Box struct {
	kind         string
	payload, end int64
}

func findMP4Box(r io.ReaderAt, start, end int64, kind string) (mp4Box, error) {
	for offset, boxes := start, 0; offset < end && boxes < maxVideoBoxes; boxes++ {
		if end-offset < 8 {
			break
		}
		var header [16]byte
		if _, err := r.ReadAt(header[:8], offset); err != nil {
			return mp4Box{}, err
		}
		length := uint64(binary.BigEndian.Uint32(header[:4]))
		head := int64(8)
		switch length {
		case 0:
			length = uint64(end - offset)
		case 1:
			if end-offset < 16 {
				return mp4Box{}, errors.New("MP4 扩展大小无效")
			}
			if _, err := r.ReadAt(header[8:], offset+8); err != nil {
				return mp4Box{}, err
			}
			head = 16
			length = binary.BigEndian.Uint64(header[8:])
		}
		if length < uint64(head) || length > uint64(end-offset) {
			return mp4Box{}, errors.New("MP4 容器大小无效")
		}
		box := mp4Box{string(header[4:8]), offset + head, offset + int64(length)}
		if box.kind == kind {
			return box, nil
		}
		offset = box.end
	}
	return mp4Box{}, errors.New("MP4 容器缺少 " + kind)
}

func inspectMP4(r io.ReaderAt, size int64) error {
	if _, err := findMP4Box(r, 0, size, "ftyp"); err != nil {
		return errors.New("无法识别 MP4 文件")
	}
	movie, err := findMP4Box(r, 0, size, "moov")
	if err != nil {
		return errors.New("无法读取 MP4 播放信息，请下载后查看")
	}
	header, err := findMP4Box(r, movie.payload, movie.end, "mvhd")
	if err != nil || header.end-header.payload < 20 {
		return errors.New("无法读取 MP4 时长，请下载后查看")
	}
	var data [32]byte
	n := min(int64(len(data)), header.end-header.payload)
	if _, err = r.ReadAt(data[:n], header.payload); err != nil {
		return err
	}
	var timescale uint32
	var duration uint64
	switch data[0] {
	case 0:
		timescale = binary.BigEndian.Uint32(data[12:16])
		duration = uint64(binary.BigEndian.Uint32(data[16:20]))
	case 1:
		if n == 32 {
			timescale = binary.BigEndian.Uint32(data[20:24])
			duration = binary.BigEndian.Uint64(data[24:32])
		}
	}
	if timescale == 0 || duration == 0 {
		return errors.New("无法读取 MP4 时长，请下载后查看")
	}
	if duration > uint64(timescale)*uint64(MaxVideoDuration/time.Second) {
		return errors.New("只能预览 1 分钟以内的 MP4，请下载后播放")
	}
	return nil
}

func videoVersion(size, modified int64) string {
	return fmt.Sprintf("mp4:%d:%d", size, modified)
}

func (f *Files) OpenVideo(id, remote, version string) (*sftp.File, int64, error) {
	c, err := f.client(id, remote)
	if err != nil {
		return nil, 0, err
	}
	r, err := c.Open(remote)
	if err != nil {
		return nil, 0, err
	}
	info, err := r.Stat()
	if err == nil && info.Mode().IsRegular() && videoVersion(info.Size(), info.ModTime().UnixMilli()) == version {
		return r, info.Size(), nil
	}
	_ = r.Close()
	return nil, 0, errors.New("远程视频已变化，请重新加载")
}
