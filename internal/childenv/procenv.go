package childenv

import (
	"bytes"
	"encoding/binary"
)

// EnvironFromProcargs2 returns the NUL-separated environment in a macOS
// kern.procargs2 buffer: argc, the exec path, NUL padding, argc argument
// strings, then the environment strings up to the first empty one. ok is false
// when buf has another form.
func EnvironFromProcargs2(buf []byte) (env []byte, ok bool) {
	if len(buf) < 4 {
		return nil, false
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, false
	}
	rest = bytes.TrimLeft(rest[i:], "\x00")
	for ; argc > 0; argc-- {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return nil, false
		}
		rest = rest[i+1:]
	}
	if end := bytes.Index(rest, []byte{0, 0}); end >= 0 {
		rest = rest[:end+1]
	}
	return rest, true
}
