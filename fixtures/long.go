package fixtures

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// GenerateLong writes an untagged WAV of any length into dir as
// "<name>.wav", for the tests whose subject is how long an item is. Its
// samples are a hole in the file (8 kHz, 8-bit, mono), so an hour costs
// no synthesis and next to no disk. Two of one length hold the same
// audio, which a scan takes for copies of one recording. It returns the
// file's path.
func GenerateLong(dir, name string, d time.Duration) (string, error) {
	const rate = 8000
	size := int64(d) * rate / int64(time.Second)
	head := make([]byte, 44)
	copy(head, "RIFF")
	binary.LittleEndian.PutUint32(head[4:], uint32(36+size))
	copy(head[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(head[16:], 16)
	binary.LittleEndian.PutUint16(head[20:], 1) // PCM
	binary.LittleEndian.PutUint16(head[22:], 1) // channels
	binary.LittleEndian.PutUint32(head[24:], rate)
	binary.LittleEndian.PutUint32(head[28:], rate) // bytes a second
	binary.LittleEndian.PutUint16(head[32:], 1)    // block align
	binary.LittleEndian.PutUint16(head[34:], 8)    // bits
	copy(head[36:], "data")
	binary.LittleEndian.PutUint32(head[40:], uint32(size))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("fixtures: long file directory: %w", err)
	}
	path := filepath.Join(dir, name+".wav")
	if err := os.WriteFile(path, head, 0o644); err != nil {
		return "", fmt.Errorf("fixtures: writing %s: %w", path, err)
	}
	if err := os.Truncate(path, int64(len(head))+size); err != nil {
		return "", fmt.Errorf("fixtures: sizing %s: %w", path, err)
	}
	return path, nil
}
