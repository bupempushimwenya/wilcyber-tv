package main

import (
	"encoding/binary"
	"os"
)

// mp4Duration reads a file's length in seconds from its 'mvhd' box. Returns 0 if unknown.
func mp4Duration(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0
	}
	return scanMP4(f, 0, fi.Size())
}

func scanMP4(f *os.File, start, end int64) float64 {
	pos := start
	hdr := make([]byte, 16)
	for pos+8 <= end {
		if _, err := f.ReadAt(hdr[:8], pos); err != nil {
			return 0
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		typ := string(hdr[4:8])
		head := int64(8)
		if size == 1 {
			if _, err := f.ReadAt(hdr[8:16], pos+8); err != nil {
				return 0
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			head = 16
		} else if size == 0 {
			size = end - pos
		}
		if size < head {
			return 0
		}
		if pos+size > end {
			size = end - pos
		}
		switch typ {
		case "moov":
			if d := scanMP4(f, pos+head, pos+size); d > 0 {
				return d
			}
		case "mvhd":
			buf := make([]byte, 32)
			n, _ := f.ReadAt(buf, pos+head)
			if n < 20 {
				return 0
			}
			var ts, dur uint64
			if buf[0] == 1 {
				if n < 32 {
					return 0
				}
				ts = uint64(binary.BigEndian.Uint32(buf[20:24]))
				dur = binary.BigEndian.Uint64(buf[24:32])
			} else {
				ts = uint64(binary.BigEndian.Uint32(buf[12:16]))
				dur = uint64(binary.BigEndian.Uint32(buf[16:20]))
			}
			if ts == 0 {
				return 0
			}
			return float64(dur) / float64(ts)
		}
		pos += size
	}
	return 0
}
