//go:build linux

package guest

import (
	"crypto/rand"
	"encoding/binary"
	"os"
	"syscall"
	"unsafe"
)

// ioctls of /dev/random (linux/random.h).
const (
	rndAddEntropy = 0x40085203 // RNDADDENTROPY: _IOW('R', 0x03, int[2])
	rndReseedCRNG = 0x5207     // RNDRESEEDCRNG: _IO('R', 0x07)
)

// reseedRandom mixes host entropy into the kernel pool, credits it and reseeds the CRNG
// at once, so a copy of a running guest stops producing the same random numbers as the
// original. Random state inside running processes is not touched.
func reseedRandom(entropy []byte) error {
	if len(entropy) == 0 {
		entropy = make([]byte, 64)
		if _, err := rand.Read(entropy); err != nil {
			return err
		}
	}
	f, err := os.OpenFile("/dev/random", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// struct rand_pool_info { int entropy_count; int buf_size; __u32 buf[]; }
	buf := make([]byte, 8+len(entropy))
	binary.NativeEndian.PutUint32(buf[0:4], uint32(len(entropy)*8))
	binary.NativeEndian.PutUint32(buf[4:8], uint32(len(entropy)))
	copy(buf[8:], entropy)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), rndAddEntropy, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		// Not root or old kernel: plain write still mixes the bytes in.
		if _, err := f.Write(entropy); err != nil {
			return err
		}
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), rndReseedCRNG, 0); e != 0 {
		return e
	}
	return nil
}
