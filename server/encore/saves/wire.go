package saves

import (
	"encoding/binary"
	"errors"
	"strings"
)

// A PUT body of the save API starts with a magic line of the title (FH3MP: "FH3S1\n", FM6MP: "FM6S1\n").

// DecodeRevision reads a PUT body: the magic line, u32 marker length, the commit marker, u16 blob count, then per blob u16 name length, name,
// u32 data length, data (little endian). Blobs left out are taken from the cloud copy's earlier revisions.
func DecodeRevision(magic string, b []byte) ([]byte, map[string][]byte, error) {
	if magic == "" || !strings.HasPrefix(string(b), magic) {
		return nil, nil, errors.New("body is not a save revision")
	}
	b = b[len(magic):]
	cut := func(n int) ([]byte, bool) {
		if n < 0 || len(b) < n {
			return nil, false
		}
		v := b[:n]
		b = b[n:]
		return v, true
	}
	l, ok := cut(4)
	if !ok {
		return nil, nil, errors.New("body is cut short")
	}
	marker, ok := cut(int(binary.LittleEndian.Uint32(l)))
	if !ok || len(marker) > 1<<16 {
		return nil, nil, errors.New("body is cut short in the commit marker")
	}
	c, ok := cut(2)
	if !ok {
		return nil, nil, errors.New("body is cut short")
	}
	n := int(binary.LittleEndian.Uint16(c))
	if n > MaxBlobs {
		return nil, nil, errors.New("too many blobs")
	}
	files := map[string][]byte{}
	for i := 0; i < n; i++ {
		nl, ok := cut(2)
		if !ok {
			return nil, nil, errors.New("body is cut short in a blob name")
		}
		name, ok := cut(int(binary.LittleEndian.Uint16(nl)))
		if !ok {
			return nil, nil, errors.New("body is cut short in a blob name")
		}
		dl, ok := cut(4)
		if !ok {
			return nil, nil, errors.New("body is cut short in a blob")
		}
		data, ok := cut(int(binary.LittleEndian.Uint32(dl)))
		if !ok {
			return nil, nil, errors.New("body is cut short in a blob")
		}
		if _, dup := files[string(name)]; dup {
			return nil, nil, errors.New("a blob is sent twice")
		}
		files[string(name)] = data
	}
	if len(b) != 0 {
		return nil, nil, errors.New("body has bytes after its blobs")
	}
	return marker, files, nil
}

// EncodeRevision makes a PUT body (the inverse of DecodeRevision).
func EncodeRevision(magic string, marker []byte, names []string, data [][]byte) []byte {
	out := []byte(magic)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(marker)))
	out = append(out, marker...)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(names)))
	for i, n := range names {
		out = binary.LittleEndian.AppendUint16(out, uint16(len(n)))
		out = append(out, n...)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data[i])))
		out = append(out, data[i]...)
	}
	return out
}
