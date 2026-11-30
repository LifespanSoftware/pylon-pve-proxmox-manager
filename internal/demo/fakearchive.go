package demo

import (
	"archive/tar"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"time"
)

// Fake archives in the formats vzdump writes, so the demo's backups (and the
// tests) pass Pylon's verification: a VMA image for VMs, a tar for containers.

const (
	vmaBlock           = 4096
	vmaBlocksPerExtent = 59 * 16 // 59 clusters of 16 blocks
	VMAHeaderSize      = 12288
)

// WriteVMA writes a VMA archive with roughly size bytes of disk data.
// progress, if set, is called after each extent with the bytes written.
func WriteVMA(w io.Writer, size int, progress func(int)) error {
	var uuid [16]byte
	_, _ = rand.Read(uuid[:])
	h := make([]byte, VMAHeaderSize)
	copy(h[0:4], "VMA\x00")
	binary.BigEndian.PutUint32(h[4:8], 1)
	copy(h[8:24], uuid[:])
	binary.BigEndian.PutUint64(h[24:32], uint64(time.Now().Unix()))
	binary.BigEndian.PutUint32(h[56:60], VMAHeaderSize)
	if _, err := w.Write(h); err != nil {
		return err
	}
	written := 0
	data := make([]byte, vmaBlocksPerExtent*vmaBlock)
	for written < size {
		blocks := min(vmaBlocksPerExtent, (size-written+vmaBlock-1)/vmaBlock)
		eh := make([]byte, 512)
		copy(eh[0:4], "VMAE")
		binary.BigEndian.PutUint16(eh[6:8], uint16(blocks))
		copy(eh[8:24], uuid[:])
		if _, err := w.Write(eh); err != nil {
			return err
		}
		chunk := data[:blocks*vmaBlock]
		_, _ = rand.Read(chunk[:min(len(chunk), 64<<10)]) // part random, part compressible
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		written += len(chunk)
		if progress != nil {
			progress(written)
		}
	}
	return nil
}

// WriteTar writes a container-style tar with roughly size bytes of files.
func WriteTar(w io.Writer, size int, progress func(int)) error {
	tw := tar.NewWriter(w)
	for _, d := range []string{"./", "./etc/", "./var/", "./var/lib/"} {
		if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Now()}); err != nil {
			return err
		}
	}
	written, i := 0, 0
	buf := make([]byte, 1<<20)
	for written < size {
		n := min(len(buf), size-written)
		_, _ = rand.Read(buf[:min(n, 64<<10)])
		if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("./var/lib/data-%03d.bin", i), Mode: 0o644, Size: int64(n), ModTime: time.Now()}); err != nil {
			return err
		}
		if _, err := tw.Write(buf[:n]); err != nil {
			return err
		}
		written += n
		i++
		if progress != nil {
			progress(written)
		}
	}
	return tw.Close()
}
